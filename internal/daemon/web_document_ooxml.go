package daemon

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

type previewArchive struct {
	files  map[string]*zip.File
	tokens int
	read   int
}

// Bound central directory records before archive/zip allocates a File per record.
// Office documents produced by these applications use a regular, single-volume ZIP.
func boundedOfficeDirectory(data []byte) bool {
	const headerSize = 22
	start := max(0, len(data)-65535-headerSize)
	for i := len(data) - headerSize; i >= start; i-- {
		if string(data[i:i+4]) != "PK\x05\x06" {
			continue
		}
		h := data[i:]
		if int(binary.LittleEndian.Uint16(h[20:])) != len(h)-headerSize {
			continue
		}
		count := int(binary.LittleEndian.Uint16(h[10:]))
		size := int64(binary.LittleEndian.Uint32(h[12:]))
		offset := int64(binary.LittleEndian.Uint32(h[16:]))
		if binary.LittleEndian.Uint32(h[4:]) != 0 || int(binary.LittleEndian.Uint16(h[8:])) != count ||
			count == 0 || count > 512 || offset+size != int64(i) {
			return false
		}
		dir := data[offset:i]
		for range count {
			if len(dir) < 46 || string(dir[:4]) != "PK\x01\x02" {
				return false
			}
			recordSize := 46 + int(binary.LittleEndian.Uint16(dir[28:])) + int(binary.LittleEndian.Uint16(dir[30:])) + int(binary.LittleEndian.Uint16(dir[32:]))
			if recordSize > len(dir) {
				return false
			}
			dir = dir[recordSize:]
		}
		return len(dir) == 0
	}
	return false
}

func openPreviewArchive(data []byte) (*previewArchive, error) {
	if !boundedOfficeDirectory(data) {
		return nil, errors.New("invalid Office archive or more than 512 entries")
	}
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(r.File) > 512 {
		return nil, errors.New("invalid Office archive or more than 512 entries")
	}
	a := &previewArchive{files: make(map[string]*zip.File)}
	var size uint64
	for _, f := range r.File {
		name := strings.TrimSuffix(f.Name, "/")
		if name == "" || name == "." || name != path.Clean(name) || strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") || strings.ContainsAny(name, "\\\x00") || (!f.Mode().IsRegular() && !f.Mode().IsDir()) || f.Flags&1 != 0 || a.files[name] != nil {
			return nil, errors.New("invalid Office archive entry")
		}
		if f.UncompressedSize64 > previewExpanded-size {
			return nil, errors.New("document archive expands beyond 24 MiB")
		}
		size += f.UncompressedSize64
		a.files[name] = f
	}
	return a, nil
}

// Scan XML with strict parsing, a bounded expansion and limits shared by all
// visited parts. No external relationship, XML directive, or archive path is opened.
func (a *previewArchive) scan(ctx context.Context, name string, visit func(xml.Token) error) error {
	f := a.files[name]
	if f == nil {
		return errors.New("missing required Office document part")
	}
	if f.UncompressedSize64 > previewXML || f.UncompressedSize64 > uint64(previewExpanded-a.read) {
		return errors.New("document XML exceeds preview limits")
	}
	r, err := f.Open()
	if err != nil {
		return errors.New("unreadable Office document part")
	}
	defer func() { _ = r.Close() }()
	buf, err := io.ReadAll(io.LimitReader(r, previewXML+1))
	if err != nil || len(buf) > previewXML {
		return errors.New("invalid or oversized Office XML")
	}
	a.read += len(buf)
	dec := xml.NewDecoder(bytes.NewReader(buf))
	depth, roots := 0, 0
	for {
		t, err := dec.Token()
		if errors.Is(err, io.EOF) && roots == 1 {
			return nil
		}
		if err != nil {
			return errors.New("malformed Office XML")
		}
		a.tokens++
		if a.tokens > 400_000 {
			return errors.New("too many Office XML tokens")
		}
		if a.tokens%1024 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		switch t.(type) {
		case xml.Directive:
			return errors.New("document XML directives are unsupported")
		case xml.StartElement:
			if depth == 0 {
				roots++
			}
			depth++
			if depth > 64 || roots > 1 {
				return errors.New("invalid Office XML nesting")
			}
		case xml.EndElement:
			depth--
		}
		if err = visit(t); err != nil {
			return err
		}
	}
}

func attr(e xml.StartElement, name string) string {
	for _, v := range e.Attr {
		if v.Name.Local == name {
			return v.Value
		}
	}
	return ""
}

func (p *documentPreview) readOffice(ctx context.Context, data []byte) error {
	a, err := openPreviewArchive(data)
	if err != nil {
		return err
	}
	remaining := previewText
	if p.Kind == "docx" {
		p.Text, err = p.officeText(ctx, a, "word/document.xml", &remaining)
		return err
	}
	base, main, entry, targetFolder := "xl", "workbook", "sheet", "worksheets"
	if p.Kind == "pptx" {
		base, main, entry, targetFolder = "ppt", "presentation", "sldId", "slides"
	}
	relationships := map[string]string{}
	err = a.scan(ctx, base+"/_rels/"+main+".xml.rels", func(t xml.Token) error {
		if e, ok := t.(xml.StartElement); ok && e.Name.Local == "Relationship" {
			if strings.EqualFold(attr(e, "TargetMode"), "External") {
				return nil
			}
			target := attr(e, "Target")
			if strings.HasPrefix(target, "/") {
				target = strings.TrimPrefix(target, "/")
			} else {
				target = base + "/" + target
			}
			if strings.ContainsAny(target, "\\:\x00") || target != path.Clean(target) || !strings.HasPrefix(target, base+"/"+targetFolder+"/") {
				return nil
			}
			id := attr(e, "Id")
			if _, dup := relationships[id]; dup {
				return errors.New("duplicate Office relationship")
			}
			relationships[id] = target
		}
		return nil
	})
	if err != nil {
		return err
	}
	type tab struct{ title, part string }
	var tabs []tab
	err = a.scan(ctx, base+"/"+main+".xml", func(t xml.Token) error {
		e, ok := t.(xml.StartElement)
		if !ok || e.Name.Local != entry {
			return nil
		}
		if len(tabs) >= previewTabs {
			p.Truncated = true
			return nil
		}
		rid := ""
		for _, at := range e.Attr {
			if at.Name.Local == "id" && (at.Name.Space == "http://schemas.openxmlformats.org/officeDocument/2006/relationships" || at.Name.Space == "http://purl.oclc.org/ooxml/officeDocument/relationships") {
				rid = at.Value
			}
		}
		if relationships[rid] == "" {
			return errors.New("invalid or external Office page relationship")
		}
		title := attr(e, "name")
		if p.Kind == "pptx" {
			title = fmt.Sprintf("Slide %d", len(tabs)+1)
		}
		tabs = append(tabs, tab{p.take(title, &remaining), relationships[rid]})
		return nil
	})
	if err != nil {
		return err
	}
	var shared []string
	if p.Kind == "xlsx" && a.files["xl/sharedStrings.xml"] != nil {
		shared, err = a.sharedStrings(ctx)
		if err != nil {
			return err
		}
	}
	for _, v := range tabs {
		section := documentSection{Title: v.title}
		if p.Kind == "pptx" {
			section.Text, err = p.officeText(ctx, a, v.part, &remaining)
		} else {
			section.Rows, err = p.sheet(ctx, a, v.part, shared, &remaining)
		}
		if err != nil {
			return err
		}
		p.Sections = append(p.Sections, section)
	}
	return nil
}

func (p *documentPreview) officeText(ctx context.Context, a *previewArchive, part string, remaining *int) (string, error) {
	var out strings.Builder
	inText := false
	appendText := func(s string) { out.WriteString(p.take(s, remaining)) }
	err := a.scan(ctx, part, func(t xml.Token) error {
		switch e := t.(type) {
		case xml.StartElement:
			switch e.Name.Local {
			case "t":
				inText = true
			case "br":
				appendText("\n")
			case "tab":
				appendText("\t")
			}
		case xml.EndElement:
			switch e.Name.Local {
			case "t":
				inText = false
			case "p":
				appendText("\n")
			}
		case xml.CharData:
			if inText {
				appendText(string(e))
			}
		}
		return nil
	})
	return strings.TrimSuffix(out.String(), "\n"), err
}

func (a *previewArchive) sharedStrings(ctx context.Context) ([]string, error) {
	var result []string
	var item strings.Builder
	inText := false
	err := a.scan(ctx, "xl/sharedStrings.xml", func(t xml.Token) error {
		switch e := t.(type) {
		case xml.StartElement:
			switch e.Name.Local {
			case "si":
				item.Reset()
			case "t":
				inText = true
			}
		case xml.CharData:
			if inText {
				item.Write(e)
			}
		case xml.EndElement:
			switch e.Name.Local {
			case "t":
				inText = false
			case "si":
				if len(result) >= 65_536 {
					return errors.New("too many spreadsheet shared strings")
				}
				result = append(result, item.String())
			}
		}
		return nil
	})
	return result, err
}

// Parse the leading column letters without allocating a sparse sheet.
func previewColumn(ref string) int {
	n := 0
	for i := 0; i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z'; i++ {
		n = n*26 + int(ref[i]-'A') + 1
		if n > previewCols {
			return previewCols
		}
	}
	return n - 1
}

func (p *documentPreview) sheet(ctx context.Context, a *previewArchive, part string, shared []string, remaining *int) ([][]string, error) {
	var rows [][]string
	var row []string
	var value strings.Builder
	var kind string
	index := 0
	inRow, inCell, inValue := false, false, false
	err := a.scan(ctx, part, func(t xml.Token) error {
		switch e := t.(type) {
		case xml.StartElement:
			switch e.Name.Local {
			case "row":
				inRow = len(rows) < previewRows
				if !inRow {
					p.Truncated = true
				}
				row = nil
			case "c":
				if !inRow {
					return nil
				}
				index = previewColumn(attr(e, "r"))
				if index < 0 {
					index = len(row)
				}
				inCell = index < previewCols
				if !inCell {
					p.Truncated = true
				}
				value.Reset()
				kind = attr(e, "t")
			case "v", "t":
				inValue = inCell
			}
		case xml.CharData:
			if inValue {
				value.Write(e)
			}
		case xml.EndElement:
			switch e.Name.Local {
			case "v", "t":
				inValue = false
			case "c":
				if inCell {
					text := value.String()
					if kind == "s" {
						n, err := strconv.Atoi(text)
						if err != nil || n < 0 || n >= len(shared) {
							return errors.New("invalid spreadsheet shared string")
						}
						text = shared[n]
					}
					if kind == "b" && (text == "0" || text == "1") {
						text = strconv.FormatBool(text == "1")
					}
					for len(row) <= index {
						row = append(row, "")
					}
					row[index] = p.take(text, remaining)
				}
				inCell = false
			case "row":
				if inRow {
					rows = append(rows, row)
				}
				inRow = false
			}
		}
		return nil
	})
	return rows, err
}
