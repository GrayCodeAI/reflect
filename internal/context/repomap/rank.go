package repomap

import (
	"path"
	"sort"
	"strings"
)

// linkEdges resolves each file's raw imports into edges to other scanned files.
// Both Go module-path imports and relative file references are handled.
func (g *Graph) linkEdges() {
	// Index packages by their directory so module-path imports can be mapped
	// back to scanned files. We approximate the module path by the directory
	// suffix: any import path whose tail matches a scanned directory links to
	// every file in that directory.
	dirFiles := make(map[string][]string)
	for rel := range g.Nodes {
		dir := path.Dir(rel)
		dirFiles[dir] = append(dirFiles[dir], rel)
	}

	for src, n := range g.Nodes {
		for _, imp := range n.Imports {
			for _, dst := range g.resolveImport(src, imp, dirFiles) {
				if _, ok := g.Nodes[dst]; ok {
					g.addEdge(src, dst, 1.0)
				}
			}
		}
	}
}

// resolveImport maps a single import target to candidate destination file paths
// within the scanned tree. Unresolvable (external) imports yield nothing.
func (g *Graph) resolveImport(src, imp string, dirFiles map[string][]string) []string {
	// Relative file reference (JS/TS/Python-relative/C include).
	if strings.HasPrefix(imp, ".") || isRelativeRef(imp) {
		base := path.Dir(src)
		joined := normalizePath(path.Clean(path.Join(base, imp)))
		var out []string
		// Try the path directly and with common source extensions.
		for _, cand := range candidateFiles(joined) {
			if _, ok := g.Nodes[cand]; ok {
				out = append(out, cand)
			}
		}
		return out
	}

	// Module path (Go module path, dotted Python/Java package, slash package).
	// Match against scanned directories by longest directory suffix.
	impSlash := strings.ReplaceAll(imp, ".", "/")
	var best string
	var bestFiles []string
	for dir, files := range dirFiles {
		if dir == "." {
			continue
		}
		// Also match the directory's base name so multi-root labels
		// (e.g. "rootA/hub") still resolve "example.com/m/hub".
		dirBase := path.Base(dir)
		if (strings.HasSuffix(impSlash, "/"+dir) || impSlash == dir ||
			strings.HasSuffix(imp, "/"+dir) || imp == dir ||
			strings.HasSuffix(impSlash, "/"+dirBase)) && len(dir) > len(best) {
			best = dir
			bestFiles = files
		}
	}
	if len(bestFiles) > 0 {
		return bestFiles
	}

	// Fall back to matching the import's final segment against file stems
	// (no extension): "hub" -> hub.py, "pkg.util" -> util.py, JS
	// `import './util'` without a leading-dot relative hit above. Prefer
	// files in the importer's own directory.
	base := impSlash
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	if ext := path.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	if base == "" || base == "." {
		return nil
	}
	srcDir := path.Dir(src)
	var sameDir, otherDir []string
	for rel := range g.Nodes {
		stem := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
		if stem == base {
			if path.Dir(rel) == srcDir {
				sameDir = append(sameDir, rel)
			} else {
				otherDir = append(otherDir, rel)
			}
		}
	}
	if len(sameDir) > 0 {
		return sameDir
	}
	return otherDir
}

// candidateFiles expands a path stem into likely file paths.
func candidateFiles(stem string) []string {
	exts := []string{"", ".go", ".py", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".rs", ".java", ".rb", ".c", ".h", ".cc", ".cpp", ".hpp"}
	out := make([]string, 0, len(exts)+1)
	for _, e := range exts {
		out = append(out, stem+e)
	}
	// index files (e.g. JS package dirs)
	out = append(out, normalizePath(path.Join(stem, "index.js")), normalizePath(path.Join(stem, "index.ts")))
	return out
}

// isRelativeRef reports whether an import string looks like a direct file
// reference (C/JS include or path with an extension) rather than a package or
// module path. Leading "." relatives are handled separately by the caller.
func isRelativeRef(imp string) bool {
	if !strings.Contains(imp, "/") {
		return false
	}
	ext := path.Ext(imp)
	return ext != "" && detectLang("x"+ext) != ""
}

// Rank runs a PageRank-like pass over the graph, filling each node's Rank.
//
// It uses the standard damped iteration with uniform teleportation. Nodes with
// no outgoing edges distribute their mass uniformly (dangling handling). The
// result is stable and deterministic.
func (g *Graph) Rank() {
	const (
		damping = 0.85
		iters   = 30
		eps     = 1e-9
	)
	n := len(g.Nodes)
	if n == 0 {
		return
	}

	rank := make(map[string]float64, n)
	out := make(map[string]float64, n)
	init := 1.0 / float64(n)
	for k := range g.Nodes {
		rank[k] = init
		for _, w := range g.edges[k] {
			out[k] += w
		}
	}

	base := (1.0 - damping) / float64(n)
	for it := 0; it < iters; it++ {
		next := make(map[string]float64, n)
		var dangling float64
		for k, r := range rank {
			if out[k] == 0 {
				dangling += r
			}
		}
		danglingShare := damping * dangling / float64(n)
		for k := range g.Nodes {
			next[k] = base + danglingShare
		}
		for src, r := range rank {
			ow := out[src]
			if ow == 0 {
				continue
			}
			for dst, w := range g.edges[src] {
				next[dst] += damping * r * (w / ow)
			}
		}
		var delta float64
		for k := range next {
			delta += abs(next[k] - rank[k])
		}
		rank = next
		if delta < eps {
			break
		}
	}

	for k, n := range g.Nodes {
		n.Rank = rank[k]
	}
}

// RankSymbols scores each symbol by how often its name is referenced from
// other scanned files, then reorders each file's symbols by descending
// score (ties keep source order). This is the symbol-level half of the
// definition/reference graph: files are ranked by Rank (PageRank over the
// import graph), symbols within a file by cross-file references. It needs
// the retained contents from scan; a hand-built graph without contents is
// left in source order.
func (g *Graph) RankSymbols() {
	if len(g.contents) == 0 {
		return
	}
	for _, node := range g.Nodes {
		for i := range node.Symbols {
			name := node.Symbols[i].Name
			if len(name) < 2 {
				continue
			}
			var refs int
			for p, content := range g.contents {
				if p == node.Path {
					continue
				}
				refs += strings.Count(content, name)
			}
			node.Symbols[i].Rank = float64(refs)
		}
		sortSymbolsByRank(node.Symbols)
	}
}

func sortSymbolsByRank(syms []Symbol) {
	sort.SliceStable(syms, func(i, j int) bool {
		return syms[i].Rank > syms[j].Rank
	})
}

// SymbolLocation is one definition site found in the graph.
type SymbolLocation struct {
	Path string
	Line int
	Kind string
}

// FindSymbol returns every definition location for name in the graph,
// ordered by file path. Used by @symbol mention expansion.
func (g *Graph) FindSymbol(name string) []SymbolLocation {
	var out []SymbolLocation
	for p, n := range g.Nodes {
		for _, s := range n.Symbols {
			if s.Name == name {
				out = append(out, SymbolLocation{Path: p, Line: s.Line, Kind: s.Kind})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Line < out[j].Line
	})
	return out
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}
