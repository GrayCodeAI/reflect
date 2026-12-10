// Package repomap is the prompt-injection shim that produces a token-budgeted
// repository overview for reflect's context layer. It builds an import/refer
// graph over the source files in root, ranks the nodes with a PageRank pass
// weighted by a bounded git-churn multiplier, and renders the highest-ranked
// files (and their top symbols) as a compact text block capped at
// Options.Budget tokens.
//
// # Relationship to internal/intelligence/repomap
//
// reflect ships a second package, internal/intelligence/repomap, that exposes
// a much larger surface: call graphs, search, quality signals, API
// scanning, incremental indexing, and so on. That package is the deep
// analysis engine. THIS package is the canonical prompt-map path: it
// produces the token-budgeted, graph-ranked repository overview injected
// into the system prompt (see docs/plans/top20-p1-repomap-context.md).
// The intelligence package's Generate is deprecated for prompt maps and
// now orders its results by this package's ranking; it remains the home
// of the deep analyses. The two packages share no extraction code; they
// share a name and a goal (a useful map of a repository).
//
// Callers that need more than a budgeted text block - symbol-level
// navigation, BM25 search, dead-code detection, OpenAPI export, etc. -
// should import internal/intelligence/repomap directly instead of
// extending this one.
//
// # Implementation notes
//
// Go files are parsed with go/parser and go/ast; other languages fall
// back to a small regex extractor. Only the standard library is used.
// Files larger than 1 MiB, hidden directories, and a small set of
// well-known build/vendor trees are skipped during the scan. The
// PageRank pass uses the standard damped iteration with dangling-mass
// redistribution and exits early once the total node-to-node delta
// drops below 1e-9. The resulting score is then multiplied by a
// git-churn factor in [1, 2] derived from the last 500 commits
// (see churn.go); non-git directories fall back to the plain
// PageRank ordering.
package repomap

import (
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Symbol is a top-level declaration extracted from a source file.
type Symbol struct {
	Name     string // declared identifier
	Kind     string // "func", "type", "const", "var", "method", etc.
	Line     int    // 1-based source line of the declaration, 0 if unknown
	Exported bool   // true if the symbol is part of the file's public surface
	// Rank is the symbol's reference score: how often the symbol name is
	// referenced from other scanned files (filled in by RankSymbols).
	Rank float64
}

// FileNode is a node in the repository graph.
type FileNode struct {
	Path    string   // path relative to the scanned root, slash-separated
	Lang    string   // detected language ("go", "python", ...)
	Symbols []Symbol // extracted symbols, in source order (reordered by RankSymbols)
	Imports []string // raw import/reference targets (module paths, file refs)
	// Rank is the combined importance score: the import-graph PageRank
	// (filled in by Rank), optionally scaled by a git-churn multiplier
	// (ApplyChurn).
	Rank float64
	// Pinned marks an explicitly listed chat file (see Options.ChatFiles).
	// Pinned files render before all others, regardless of rank.
	Pinned bool
}

// Graph is the in-memory representation of a scanned repository.
type Graph struct {
	// Nodes is keyed by relative path.
	Nodes map[string]*FileNode
	// edges[a][b] is the weight of references from file a to file b.
	edges map[string]map[string]float64
	// contents holds each scanned file's source for symbol reference
	// counting (RankSymbols). Empty when the graph was built by hand.
	contents map[string]string
}

// Options configures a RepoMap build.
type Options struct {
	// Budget is the approximate maximum number of tokens the emitted map may
	// occupy. Values <= 0 fall back to DefaultBudget.
	Budget int
	// MaxSymbolsPerFile caps how many symbols are listed per file. Values <= 0
	// fall back to DefaultMaxSymbolsPerFile.
	MaxSymbolsPerFile int
	// ExportedOnly, when true, lists only exported/public symbols.
	ExportedOnly bool
	// Roots, when non-empty, names multiple roots to scan (multi-root
	// folders). Build/RepoMap use it via BuildRoots/RepoMapRoots; the
	// single-root entry points ignore it.
	Roots []string
	// ChatFiles lists files the user explicitly put in the chat. Matching
	// nodes are pinned and render first. Entries may be absolute, relative
	// to a root, or root-prefixed paths as rendered by a multi-root build.
	ChatFiles []string
}

const (
	// DefaultBudget is the token budget used when Options.Budget <= 0.
	DefaultBudget = 1024
	// DefaultMaxSymbolsPerFile caps per-file symbol output by default.
	DefaultMaxSymbolsPerFile = 12
)

// RepoMap scans root, ranks files, and returns a compact map string within the
// given token budget. A budget <= 0 uses DefaultBudget.
//
// Ranking combines the import-graph PageRank pass with a bounded git-churn
// multiplier: files touched often in the last DefaultChurnCommits commits are
// boosted (up to 2x) relative to their PageRank score. Outside a git repo, or
// on any git error, churn contributes nothing and the ordering is the pure
// PageRank result.
//
// This is the primary entry point requested by the context layer.
func RepoMap(root string, budget int) (string, error) {
	g, err := Build(root)
	if err != nil {
		return "", err
	}
	g.Rank()
	g.RankSymbols()
	g.ApplyChurn(ChurnMultipliers(GitChurn(root, DefaultChurnCommits)))
	return g.Render(Options{Budget: budget}), nil
}

// RepoMapRoots is RepoMap over multiple roots with explicit chat files.
// Paths are prefixed with each root's label when more than one root is
// given. Chat files are pinned to render first. Churn is applied per root.
func RepoMapRoots(roots []string, chatFiles []string, budget int) (string, error) {
	g, err := BuildRoots(roots, chatFiles)
	if err != nil {
		return "", err
	}
	g.Rank()
	g.RankSymbols()
	labels := RootLabels(roots)
	for i, root := range roots {
		mults := ChurnMultipliers(GitChurn(root, DefaultChurnCommits))
		if len(roots) > 1 {
			prefixed := make(map[string]float64, len(mults))
			for p, m := range mults {
				prefixed[labels[i]+"/"+p] = m
			}
			mults = prefixed
		}
		g.ApplyChurn(mults)
	}
	return g.Render(Options{Budget: budget}), nil
}

// BuildWithOptions scans opts.Roots (or the single root argument when
// Roots is empty) and pins opts.ChatFiles.
func BuildWithOptions(root string, opts Options) (*Graph, error) {
	roots := opts.Roots
	if len(roots) == 0 {
		roots = []string{root}
	}
	return BuildRoots(roots, opts.ChatFiles)
}

// BuildRoots scans every root into one graph and pins chatFiles. With a
// single root, node paths are root-relative as in Build. With several
// roots, each path is prefixed with the root's label (its directory base
// name, suffixed on collision) so identically named files from different
// roots stay distinct.
func BuildRoots(roots []string, chatFiles []string) (*Graph, error) {
	g := &Graph{
		Nodes:    make(map[string]*FileNode),
		edges:    make(map[string]map[string]float64),
		contents: make(map[string]string),
	}
	labels := RootLabels(roots)
	for i, root := range roots {
		prefix := ""
		if len(roots) > 1 {
			prefix = labels[i]
		}
		if err := g.scanRoot(root, prefix); err != nil {
			return nil, err
		}
	}
	g.linkEdges()
	g.PinFiles(chatFiles)
	return g, nil
}

// RootLabels returns a deterministic, unique label per root: the base name
// of the cleaned absolute root path, suffixed -2, -3, ... on collision.
func RootLabels(roots []string) []string {
	labels := make([]string, len(roots))
	seen := make(map[string]int)
	for i, root := range roots {
		label := filepath.Base(filepath.Clean(root))
		if label == "." || label == "" || label == string(filepath.Separator) {
			if abs, err := filepath.Abs(root); err == nil {
				label = filepath.Base(abs)
			}
		}
		seen[label]++
		if n := seen[label]; n > 1 {
			label = label + "-" + strconv.Itoa(n)
		}
		labels[i] = normalizePath(label)
	}
	return labels
}

// PinFiles marks nodes matching any chatFiles entry as Pinned. An entry
// matches a node when it equals the node path, the node path ends with
// "/" + entry, or the entry (as a path) ends with the node path. Absolute
// entries therefore match by suffix.
func (g *Graph) PinFiles(chatFiles []string) {
	for _, cf := range chatFiles {
		cf = normalizePath(strings.TrimSpace(strings.TrimPrefix(cf, "./")))
		if cf == "" {
			continue
		}
		for p, n := range g.Nodes {
			if p == cf || strings.HasSuffix(p, "/"+cf) || strings.HasSuffix(cf, "/"+p) {
				n.Pinned = true
			}
		}
	}
}

// Build scans root and returns the populated graph (without ranking).
func Build(root string) (*Graph, error) {
	g := &Graph{
		Nodes:    make(map[string]*FileNode),
		edges:    make(map[string]map[string]float64),
		contents: make(map[string]string),
	}
	if err := g.scan(root); err != nil {
		return nil, err
	}
	g.linkEdges()
	return g, nil
}

// addEdge records a reference of the given weight from src to dst.
func (g *Graph) addEdge(src, dst string, weight float64) {
	if src == dst {
		return
	}
	m := g.edges[src]
	if m == nil {
		m = make(map[string]float64)
		g.edges[src] = m
	}
	m[dst] += weight
}

// rankedFiles returns nodes sorted by descending rank, then ascending path for
// deterministic ordering. Pinned (chat) files always come first.
func (g *Graph) rankedFiles() []*FileNode {
	nodes := make([]*FileNode, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Pinned != nodes[j].Pinned {
			return nodes[i].Pinned
		}
		if nodes[i].Rank != nodes[j].Rank {
			return nodes[i].Rank > nodes[j].Rank
		}
		return nodes[i].Path < nodes[j].Path
	})
	return nodes
}

// dedupeStrings returns xs with duplicates removed, preserving first-seen order.
func dedupeStrings(xs []string) []string {
	seen := make(map[string]struct{}, len(xs))
	out := xs[:0]
	for _, x := range xs {
		if _, ok := seen[x]; ok {
			continue
		}
		seen[x] = struct{}{}
		out = append(out, x)
	}
	return out
}

// normalizePath converts an OS path to a slash-separated relative path.
func normalizePath(p string) string {
	return strings.ReplaceAll(p, "\\", "/")
}
