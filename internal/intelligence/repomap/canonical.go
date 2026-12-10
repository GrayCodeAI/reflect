package repomap

// canonical.go: the canonical, token-budgeted prompt map lives in
// internal/context/repomap (see docs/plans/top20-p1-repomap-context.md).
// This file consolidates the two implementations: Generate now orders its
// files by the canonical graph rank, and GenerateRoots provides the
// multi-root, chat-file-pinned variant of the legacy API. Generate and
// Format remain for existing callers (symbol graph, hierarchy, watcher)
// but are deprecated for prompt injection; new prompt-map callers should
// use internal/context/repomap directly.

import (
	"path/filepath"
	"sort"
	"strings"

	ctxrepomap "github.com/GrayCodeAI/reflect/internal/context/repomap"
)

// orderByCanonicalRank reorders rm.Files by the canonical context/repomap
// ranking for dir (PageRank over the import graph, ties by path). Files
// the canonical scanner does not know (languages it does not extract)
// keep their relative order after all ranked files. On any error the
// alphabetical order from Generate is preserved.
func orderByCanonicalRank(rm *RepoMap, dir string) {
	if rm == nil || len(rm.Files) == 0 {
		return
	}
	g, err := ctxrepomap.Build(dir)
	if err != nil || g == nil {
		return
	}
	g.Rank()
	rankOf := func(p string) (float64, bool) {
		n := g.Nodes[filepath.ToSlash(p)]
		if n == nil {
			return 0, false
		}
		return n.Rank, true
	}
	sort.SliceStable(rm.Files, func(i, j int) bool {
		ri, oki := rankOf(rm.Files[i].Path)
		rj, okj := rankOf(rm.Files[j].Path)
		if oki != okj {
			return oki
		}
		if oki && ri != rj {
			return ri > rj
		}
		return rm.Files[i].Path < rm.Files[j].Path
	})
}

// GenerateRoots generates a RepoMap across several roots (multi-root
// folders). With more than one root each file path is prefixed with its
// root's label. Files matching chatFiles (absolute, root-relative, or
// label-prefixed) are pinned first, in canonical rank order. It is the
// legacy-API counterpart of context/repomap.RepoMapRoots.
func GenerateRoots(roots []string, chatFiles []string, opts Options) (*RepoMap, error) {
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = 500
	}
	merged := &RepoMap{}
	labels := ctxrepomap.RootLabels(roots)
	remaining := opts.MaxFiles
	for i, root := range roots {
		o := opts
		o.MaxFiles = remaining
		rm, err := Generate(root, o)
		if err != nil {
			return nil, err
		}
		for _, fm := range rm.Files {
			if len(roots) > 1 {
				fm.Path = labels[i] + "/" + fm.Path
			}
			merged.Files = append(merged.Files, fm)
		}
		remaining = opts.MaxFiles - len(merged.Files)
		if remaining <= 0 {
			break
		}
	}
	// Pin chat files first (stable, preserving canonical rank order).
	isChat := make(map[string]bool, len(chatFiles))
	for _, cf := range chatFiles {
		isChat[filepath.ToSlash(strings.TrimSpace(cf))] = true
	}
	sort.SliceStable(merged.Files, func(i, j int) bool {
		return isChatFile(merged.Files[i].Path, isChat) && !isChatFile(merged.Files[j].Path, isChat)
	})
	merged.TokenEst = estimateTokens(merged)
	return merged, nil
}

func isChatFile(path string, chatFiles map[string]bool) bool {
	if chatFiles[path] {
		return true
	}
	for cf := range chatFiles {
		if strings.HasSuffix(path, "/"+cf) || strings.HasSuffix(cf, "/"+path) {
			return true
		}
	}
	return false
}
