package daemon

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/harness/document"
)

const (
	officeRel  = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	packageRel = "http://schemas.openxmlformats.org/package/2006/relationships"
)

type previewPart struct{ name, body string }

func officeZip(t *testing.T, parts ...previewPart) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, p := range parts {
		f, err := z.Create(p.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(p.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func previewOfficeFixture(t *testing.T, kind string) []byte {
	t.Helper()
	rel := func(id, typ, target string) string {
		return `<Relationship Id="` + id + `" Type="` + officeRel + "/" + typ + `" Target="` + target + `"/>`
	}
	rels := func(contents string) string {
		return `<Relationships xmlns="` + packageRel + `">` + contents + "</Relationships>"
	}
	var main, mime string
	var parts []previewPart
	var extraTypes string
	override := func(part, contentType string) string {
		return `<Override PartName="/` + part + `" ContentType="` + contentType + `"/>`
	}
	switch kind {
	case "docx":
		main, mime = "word/document.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"
		parts = []previewPart{{main, `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>Hello </w:t></w:r><w:r><w:t>world</w:t></w:r></w:p><w:p><w:r><w:t>&lt;script&gt;literal&lt;/script&gt;</w:t></w:r></w:p></w:body></w:document>`}}
	case "pptx":
		main, mime = "ppt/presentation.xml", "application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"
		slide := func(txt string) string {
			return `<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>` + txt + `</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
		}
		parts = []previewPart{
			{main, `<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="` + officeRel + `"><p:sldIdLst><p:sldId id="256" r:id="rB"/><p:sldId id="257" r:id="rA"/></p:sldIdLst></p:presentation>`},
			{"ppt/_rels/presentation.xml.rels", rels(rel("rA", "slide", "slides/slide1.xml") + rel("rB", "slide", "slides/slide2.xml"))},
			{"ppt/slides/slide1.xml", slide("Last")},
			{"ppt/slides/slide2.xml", slide("First")},
		}
		for _, p := range parts[2:] {
			extraTypes += override(p.name, "application/vnd.openxmlformats-officedocument.presentationml.slide+xml")
		}
	case "xlsx":
		main, mime = "xl/workbook.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"
		sheet := `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="C1"><f>1+1</f><v>2</v></c><c r="D1" t="inlineStr"><is><t>inline</t></is></c><c r="E1" t="b"><v>1</v></c></row></sheetData></worksheet>`
		parts = []previewPart{
			{main, `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="` + officeRel + `"><sheets><sheet name="Budget" sheetId="1" r:id="rS"/></sheets></workbook>`},
			{"xl/_rels/workbook.xml.rels", rels(rel("rS", "worksheet", "worksheets/custom.xml") + rel("rT", "sharedStrings", "sharedStrings.xml"))},
			{"xl/worksheets/custom.xml", sheet},
			{"xl/sharedStrings.xml", `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><r><t>Shared </t></r><r><t>value</t></r></si></sst>`},
		}
		extraTypes = override(parts[2].name, "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml") + override(parts[3].name, "application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml")
	}
	parts = append(parts, previewPart{"[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>` + override(main, mime) + extraTypes + "</Types>"}, previewPart{"_rels/.rels", rels(rel("rOffice", "officeDocument", main))})
	return officeZip(t, parts...)
}

func TestBrowserDocumentPreviewOffice(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	s := New(Config{APIKey: "preview-test", BrowserPairingCode: "test"}, nil)
	defer s.Stop(context.Background())
	s.apiLimiter.burst = 100
	for _, kind := range []string{"docx", "xlsx", "pptx"} {
		t.Run(kind, func(t *testing.T) {
			resp := browserRequest(s, "POST", "/web/document-preview?format="+kind, s.apiKey, testWebOrigin, string(previewOfficeFixture(t, kind)))
			var p documentPreview
			if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &p) != nil || p.Kind != kind {
				t.Fatalf("%d %s", resp.Code, resp.Body)
			}
			switch kind {
			case "docx":
				if p.Text != "Hello world\n<script>literal</script>" || strings.Contains(resp.Body.String(), "<script>") {
					t.Fatal(p.Text)
				}
			case "xlsx":
				if len(p.Sections) != 1 || p.Sections[0].Title != "Budget" || len(p.Sections[0].Rows) != 1 || strings.Join(p.Sections[0].Rows[0], "|") != "Shared value||2|inline|true" {
					t.Fatal(p.Sections)
				}
			case "pptx":
				if len(p.Sections) != 2 || p.Sections[0].Text != "First" || p.Sections[0].Title != "Slide 1" || p.Sections[1].Text != "Last" {
					t.Fatal(p.Sections)
				}
			}
		})
	}
}

func TestBrowserDocumentPreviewAccessAndKinds(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	s := New(Config{APIKey: "preview-test", BrowserPairingCode: "test"}, nil)
	defer s.Stop(context.Background())
	s.apiLimiter.burst = 100
	for _, tc := range []struct {
		key, origin, kind, body string
		code                    int
	}{
		{"", testWebOrigin, "text", "hello", 401},
		{s.apiKey, "https://another.example", "text", "hello", 403},
		{s.apiKey, "", "text", "hello", 403},
		{s.apiKey, testWebOrigin, "path", "/any/file", 415},
		{s.apiKey, testWebOrigin, "text", "\xff", 422},
		{s.apiKey, testWebOrigin, "text", "a\x00b", 422},
		{s.apiKey, testWebOrigin, "image", "<svg/>", 422},
		{s.apiKey, testWebOrigin, "markdown", "# Readme\n<script>literal</script>", 200},
	} {
		r := browserRequest(s, "POST", "/web/document-preview?format="+tc.kind, tc.key, tc.origin, tc.body)
		if r.Code != tc.code {
			t.Fatalf("format=%s: %d %s", tc.kind, r.Code, r.Body)
		}
		if tc.code == 200 && (strings.Contains(r.Body.String(), "<script>") || r.Header().Get("X-Content-Type-Options") != "nosniff") {
			t.Fatal(r.Body)
		}
	}
	r := browserRequest(s, "POST", "/web/document-preview?format=text", s.apiKey, testWebOrigin, strings.Repeat("é", previewText))
	var text documentPreview
	if json.Unmarshal(r.Body.Bytes(), &text) != nil || !text.Truncated || len(text.Text) != previewText {
		t.Fatal("text truncation", r.Code)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.Set(0, 0, color.RGBA{R: 8, A: 255})
	var imageBody bytes.Buffer
	if err := png.Encode(&imageBody, img); err != nil {
		t.Fatal(err)
	}
	r = browserRequest(s, "POST", "/web/document-preview?format=image", s.apiKey, testWebOrigin, imageBody.String())
	cfg, err := png.DecodeConfig(r.Body)
	if r.Code != 200 || r.Header().Get("Content-Type") != "image/png" || err != nil || cfg.Width != 2 {
		t.Fatalf("raster preview: %d, %v", r.Code, err)
	}
	// A valid PNG header can advertise a large canvas with very few bytes.
	large := bytes.Clone(imageBody.Bytes())
	binary.BigEndian.PutUint32(large[16:20], 5000)
	binary.BigEndian.PutUint32(large[20:24], 5000)
	binary.BigEndian.PutUint32(large[29:33], crc32.ChecksumIEEE(large[12:29]))
	r = browserRequest(s, "POST", "/web/document-preview?format=image", s.apiKey, testWebOrigin, string(large))
	if r.Code != http.StatusUnprocessableEntity || !strings.Contains(r.Body.String(), "million pixels") {
		t.Fatal("image area limit", r.Code, r.Body)
	}
}

func TestDocumentPreviewRejectsUnsafeOrOversizedArchives(t *testing.T) {
	short := previewPart{"word/document.xml", "<document/>"}
	deep := strings.Repeat("<x>", 65) + strings.Repeat("</x>", 65)
	directive := previewPart{short.name, "<!DOCTYPE document><document/>"}
	oversized := append([]byte{}, officeZip(t, short)...)
	central := bytes.Index(oversized, []byte{'P', 'K', 1, 2})
	if central < 0 {
		t.Fatal("missing fixture central directory")
	}
	// Exceed the advertised expansion budget in the directory only. The
	// test never constructs or inflates a large payload.
	binary.LittleEndian.PutUint32(oversized[central+24:], previewExpanded+1)
	cases := map[string][]byte{
		"escape":      officeZip(t, short, previewPart{"../outside.xml", "<x/>"}),
		"duplicate":   officeZip(t, short, short),
		"declaration": officeZip(t, directive),
		"nesting":     officeZip(t, previewPart{short.name, deep}),
		"expansion":   oversized,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			p := documentPreview{Kind: "docx"}
			if err := p.readOffice(t.Context(), data); err == nil {
				t.Fatal("invalid archive accepted")
			}
		})
	}
	links := `<Relationships><Relationship Id="r" TargetMode="External" Target="https://example.invalid/sheet"/></Relationships>`
	book := `<workbook xmlns:r="` + officeRel + `"><sheets><sheet name="external" r:id="r"/></sheets></workbook>`
	p := documentPreview{Kind: "xlsx"}
	if err := p.readOffice(t.Context(), officeZip(t, previewPart{"xl/workbook.xml", book}, previewPart{"xl/_rels/workbook.xml.rels", links})); err == nil {
		t.Fatal("external Office relationship accepted")
	}
}

func TestDocumentPreviewLimits(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	s := New(Config{APIKey: "preview-limit-test", BrowserPairingCode: "test"}, nil)
	defer s.Stop(context.Background())
	resp := browserRequest(s, "POST", "/web/document-preview?format=text", s.apiKey, testWebOrigin, strings.Repeat("a", previewUpload+1))
	if resp.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("upload cap: %d", resp.Code)
	}
	parts := make([]previewPart, 513)
	for i := range parts {
		parts[i] = previewPart{strconv.Itoa(i), "x"}
	}
	if _, err := openPreviewArchive(officeZip(t, parts...)); err == nil {
		t.Fatal("accepted >512 entries")
	}
	// The central directory must agree with the footer's count, including
	// archives whose footer underreports the number of physical records.
	packed := officeZip(t, previewPart{"a", "x"}, previewPart{"b", "x"})
	end := bytes.LastIndex(packed, []byte{'P', 'K', 5, 6})
	binary.LittleEndian.PutUint16(packed[end+8:], 1)
	binary.LittleEndian.PutUint16(packed[end+10:], 1)
	if _, err := openPreviewArchive(packed); err == nil {
		t.Fatal("accepted underreported directory")
	}
	row := `<row><c r="A1" t="inlineStr"><is><t>one</t></is></c><c r="XFD1" t="inlineStr"><is><t>beyond preview</t></is></c></row>`
	a, err := openPreviewArchive(officeZip(t, previewPart{"sheet.xml", "<worksheet><sheetData>" + strings.Repeat(row, previewRows+1) + "</sheetData></worksheet>"}))
	if err != nil {
		t.Fatal(err)
	}
	p := documentPreview{}
	remaining := previewText
	rows, err := p.sheet(t.Context(), a, "sheet.xml", nil, &remaining)
	if err != nil || !p.Truncated || len(rows) != previewRows || len(rows[0]) != 1 || rows[0][0] != "one" {
		t.Fatal("row/column bounds", err)
	}
}

// The preview budget cut must not tear a multi-byte rune straddling it.
func TestDocumentPreviewTakeAstralCutStaysValidUTF8(t *testing.T) {
	p := documentPreview{}
	remaining := 10
	got := p.take(strings.Repeat("a", 9)+"\U0001F680"+strings.Repeat("b", 20), &remaining)
	if !utf8.ValidString(got) {
		t.Fatalf("take result is not valid UTF-8: %q", got)
	}
	if !p.Truncated {
		t.Fatal("expected Truncated")
	}
	if len(got) > 10 {
		t.Fatalf("take result exceeds the budget: %d bytes", len(got))
	}
	if remaining != 10-len(got) {
		t.Fatalf("remaining = %d, want %d", remaining, 10-len(got))
	}
}

func TestBrowserDocumentProviderControlsDiscoveryAndManualRequests(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	var provider document.Provider
	var n int
	s := New(Config{APIKey: "preview-plugin", BrowserPairingCode: "local", BrowserDocument: func() document.Provider { return provider }}, nil)
	query := func(method, key, body string) (int, string) {
		reply := browserRequest(s, method, "/web/document-preview?format=text", key, testWebOrigin, body)
		return reply.Code, reply.Body.String()
	}
	if code, _ := query("GET", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("discovery without a key: %d", code)
	}
	if code, body := query("GET", s.apiKey, ""); code != 200 || !strings.Contains(body, `"enabled":false`) {
		t.Fatal(code, body)
	}
	if code, _ := query("POST", s.apiKey, "hidden"); code != http.StatusForbidden {
		t.Fatalf("disabled renderer: %d", code)
	}
	provider = func(_ context.Context, format string, b []byte) (document.View, error) {
		n++
		if format != "text" {
			t.Fatalf("format = %s", format)
		}
		return document.View{Kind: "untrusted", Text: strings.ToUpper(string(b))}, nil
	}
	if code, body := query("GET", s.apiKey, ""); code != 200 || !strings.Contains(body, `"enabled":true`) {
		t.Fatal(code, body)
	}
	if code, _ := query("POST", "", "hidden"); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated render: %d", code)
	}
	if code, body := query("POST", s.apiKey, "test data"); code != 200 || !strings.Contains(body, `"text":"TEST DATA"`) || !strings.Contains(body, `"kind":"text"`) || n != 1 {
		t.Fatal(code, body, n)
	}
	provider = func(context.Context, string, []byte) (document.View, error) {
		return document.View{Sections: []document.Section{{Rows: [][]string{{strings.Repeat("a", previewText+1)}}}}}, nil
	}
	if code, _ := query("POST", s.apiKey, ""); code != http.StatusUnprocessableEntity {
		t.Fatalf("oversized provider result: %d", code)
	}
}
