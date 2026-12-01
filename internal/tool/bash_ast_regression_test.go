package tool

import (
	"testing"
)

func TestBashASTNoPanicOnMalformedInputs(t *testing.T) {
	cases := []string{
		"",
		"(",
		")",
		"$(",
		"${",
		"`",
		"<<",
		">(",
		"<(",
		"((((",
		"))))",
		"echo \"$(x",
		"x'unclosed",
		"a\"b",
		"\\",
		"<<<",
		"<<EOF\n",
		"echo $(rm -rf /)",
		"$( $( $( x ) ) )",
		"\x00\x01\x02",
	}
	for _, c := range cases {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("bashASTAnalyze panicked on %q: %v", c, r)
				}
			}()
			_ = bashASTAnalyze(c)
		}()
	}
}
