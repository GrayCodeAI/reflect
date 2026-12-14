package toolsafety

import "testing"

func TestCodeLanguageResolution(t *testing.T) {
	cases := []struct {
		path string
		lang string
		hint string
	}{
		{"src/main.go", "go", "go"},
		{"app/Component.TSX", "typescript", "tsx"},
		{"C:\\dir\\main.PS1", "powershell", "ps1"},
		{".env", "dotenv", "env"},
		{"infra/main.tf", "hcl", "tf"},
		{".gitignore", "", ""},
		{"Makefile", "", ""},
		{"secret.pem", "", ""},
	}
	for _, tc := range cases {
		if got := LanguageForPath(tc.path); got != tc.lang {
			t.Errorf("LanguageForPath(%q) = %q, want %q", tc.path, got, tc.lang)
		}
		if got := ReadLangHintForPath(tc.path); got != tc.hint {
			t.Errorf("ReadLangHintForPath(%q) = %q, want %q", tc.path, got, tc.hint)
		}
	}
}
