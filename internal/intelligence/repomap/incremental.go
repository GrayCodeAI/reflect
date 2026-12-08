// incremental.go defines the CodeIndexer interface
// (the contract the repomap package uses to push code chunks to and
// query code chunks from a downstream store such as the memory package's
// HarrierBridge) and IncrementalReindex, which diffs the project tree
// against a CodeIndexer's known file set and reindexes only added or
// changed files, removing deleted ones. ComputeFileHash returns the
// SHA-256 used to detect content changes.
package repomap

// CodeIndexer is the interface used by IncrementalReindex to store and query
// code chunks. The memory package's HarrierBridge implements this interface.
type CodeIndexer interface {
	IndexCodeChunk(path, content, symbol, lang string, start, end, tokens int, hash string) error
	SearchCode(query string, limit int) ([]CodeSearchResult, error)
	GetFileHash(path string) (string, error)
	ClearFileChunks(path string) error
	ListIndexedPaths() ([]string, error)
}

// CodeSearchResult represents a code chunk returned by a search.
type CodeSearchResult struct {
	Path      string
	StartLine int
	EndLine   int
	Content   string
	Symbol    string
	Score     float64
}
