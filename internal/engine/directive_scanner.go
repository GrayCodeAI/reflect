package engine

// Directive is a parsed reflect: comment from source code.
type Directive struct {
	File    string
	Line    int
	Command string
	Context string
}
