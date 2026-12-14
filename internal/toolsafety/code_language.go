package toolsafety

import "strings"

var languageExtensions = map[string][]string{
	"typescript":     {"ts", "tsx", "mts", "cts"},
	"javascript":     {"js", "jsx", "mjs", "cjs"},
	"shellscript":    {"sh", "bash", "zsh"},
	"fish":           {"fish"},
	"json":           {"json", "jsonc", "jsonl", "ndjson", "ipynb"},
	"csv":            {"csv"},
	"python":         {"py", "pyw", "pyi"},
	"ruby":           {"rb", "rake", "gemspec"},
	"go":             {"go"},
	"rust":           {"rs"},
	"java":           {"java"},
	"c":              {"c", "h"},
	"cpp":            {"cc", "cpp", "cxx", "hh", "hpp", "hxx"},
	"csharp":         {"cs"},
	"kotlin":         {"kt", "kts"},
	"swift":          {"swift"},
	"php":            {"php"},
	"yaml":           {"yaml", "yml"},
	"toml":           {"toml"},
	"ini":            {"ini", "conf", "cfg", "properties"},
	"dotenv":         {"env"},
	"log":            {"log"},
	"diff":           {"diff", "patch"},
	"http":           {"http"},
	"markdown":       {"md", "markdown"},
	"mdx":            {"mdx"},
	"rst":            {"rst"},
	"latex":          {"tex", "sty", "cls"},
	"bibtex":         {"bib"},
	"asciidoc":       {"adoc"},
	"html":           {"html", "htm", "xhtml"},
	"css":            {"css"},
	"scss":           {"scss"},
	"less":           {"less"},
	"sql":            {"sql"},
	"xml":            {"xml", "xsd", "xsl", "xslt", "plist", "svg"},
	"lua":            {"lua"},
	"bat":            {"bat", "cmd"},
	"powershell":     {"ps1", "psm1", "psd1"},
	"r":              {"r"},
	"julia":          {"jl"},
	"dart":           {"dart"},
	"scala":          {"scala"},
	"clojure":        {"clj", "cljs", "edn"},
	"erlang":         {"erl", "hrl"},
	"elixir":         {"ex", "exs"},
	"haskell":        {"hs"},
	"fsharp":         {"fs", "fsi", "fsx"},
	"vb":             {"vb"},
	"perl":           {"pl", "pm"},
	"verilog":        {"v"},
	"system-verilog": {"sv", "svh"},
	"graphql":        {"graphql", "gql"},
	"proto":          {"proto"},
	"hcl":            {"tf", "tfvars", "hcl"},
	"nix":            {"nix"},
	"vue":            {"vue"},
	"svelte":         {"svelte"},
	"make":           {"makefile", "mk"},
	"cmake":          {"cmake"},
	"groovy":         {"gradle", "groovy"},
}

var readLangByExtension = map[string]string{
	"tsx":    "tsx",
	"jsx":    "jsx",
	"tf":     "tf",
	"tfvars": "tfvars",
	"gradle": "gradle",
}

var shortByLanguage = map[string]string{
	"typescript": "ts", "javascript": "js", "shellscript": "sh", "fish": "fish",
	"json": "json", "csv": "csv", "python": "py", "ruby": "rb", "go": "go",
	"rust": "rs", "java": "java", "c": "c", "cpp": "cpp", "csharp": "cs",
	"kotlin": "kotlin", "swift": "swift", "php": "php", "yaml": "yaml",
	"toml": "toml", "ini": "ini", "dotenv": "env", "log": "log", "diff": "diff",
	"http": "http", "markdown": "md", "mdx": "mdx", "rst": "rst", "latex": "tex",
	"bibtex": "bib", "asciidoc": "adoc", "html": "html", "css": "css",
	"scss": "scss", "less": "less", "sql": "sql", "xml": "xml", "lua": "lua",
	"bat": "bat", "powershell": "ps1", "r": "r", "julia": "jl", "dart": "dart",
	"scala": "scala", "clojure": "clj", "erlang": "erl", "elixir": "ex",
	"haskell": "hs", "fsharp": "fs", "vb": "vb", "perl": "pl", "verilog": "v",
	"system-verilog": "sv", "graphql": "graphql", "proto": "proto", "hcl": "hcl",
	"nix": "nix", "vue": "vue", "svelte": "svelte", "make": "make",
	"cmake": "cmake", "groovy": "groovy",
}

var extToLanguage = func() map[string]string {
	m := make(map[string]string)
	for lang, exts := range languageExtensions {
		for _, ext := range exts {
			m[ext] = lang
		}
	}
	return m
}()

func extensionForPath(p string) string {
	slash := max(strings.LastIndexByte(p, '/'), strings.LastIndexByte(p, '\\'))
	base := p[slash+1:]
	dot := strings.LastIndexByte(base, '.')
	if dot < 0 {
		return ""
	}
	return strings.ToLower(base[dot+1:])
}

// LanguageForPath resolves the canonical syntax-highlighting grammar id for a
// filename or path (case-insensitively), or "" when unrecognized.
// Ported from DeepSeek-Harness @deepseek-ai/dsh-util-code-language.
func LanguageForPath(path string) string {
	ext := extensionForPath(path)
	if ext == "" {
		return ""
	}
	return extToLanguage[ext]
}

// ReadLangHintForPath returns the short persisted language tag (e.g. "ts",
// "tsx", "py", "ps1") matching DSH's read card hint conventions, or "" when
// unrecognized.
func ReadLangHintForPath(path string) string {
	ext := extensionForPath(path)
	if ext == "" {
		return ""
	}
	canonical := extToLanguage[ext]
	if canonical == "" {
		return ""
	}
	if override, ok := readLangByExtension[ext]; ok {
		return override
	}
	return shortByLanguage[canonical]
}
