package tool

import (
	"bytes"
	"fmt"
	"strings"
)

// BOM bytes for common encodings
var (
	bomUTF8    = []byte{0xEF, 0xBB, 0xBF}
	bomUTF16LE = []byte{0xFF, 0xFE}
	bomUTF16BE = []byte{0xFE, 0xFF}
)

// StripBOM removes Byte Order Mark from file content if present.
func StripBOM(data []byte) []byte {
	if bytes.HasPrefix(data, bomUTF8) {
		return data[3:]
	}
	if bytes.HasPrefix(data, bomUTF16LE) || bytes.HasPrefix(data, bomUTF16BE) {
		return data[2:]
	}
	return data
}

// DecodeFileContent reads file bytes and returns clean UTF-8 string.
// Strips BOM, detects binary (null bytes in first 8KB), handles common encodings.
func DecodeFileContent(data []byte) (string, error) {
	if IsBinaryData(data) {
		return "", fmt.Errorf("binary file detected")
	}
	cleaned := StripBOM(data)
	return string(cleaned), nil
}

// IsBinaryData checks for null bytes in the first 8KB.
func IsBinaryData(data []byte) bool {
	check := data
	if len(check) > 8192 {
		check = check[:8192]
	}
	for _, b := range check {
		if b == 0 {
			return true
		}
	}
	return false
}

func unixLineEndings(text string) string {
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// replaceSpan replaces a part of raw, given by its position in
// unixLineEndings(raw). Every other line keeps its ending; the new lines get
// the usual ending of the text they replace, or of the file.
func replaceSpan(raw string, start, length int, text string) string {
	from, to := rawOffset(raw, start), rawOffset(raw, start+length)
	sample := raw[from:to]
	if !strings.Contains(sample, "\n") {
		sample = raw
	}
	if 2*strings.Count(sample, "\r\n") > strings.Count(sample, "\n") {
		text = strings.ReplaceAll(unixLineEndings(text), "\n", "\r\n")
	}
	return raw[:from] + text + raw[to:]
}

// rawOffset converts a position in unixLineEndings(raw) to one in raw.
func rawOffset(raw string, unixOffset int) int {
	pos := 0
	for ; unixOffset > 0; unixOffset-- {
		if strings.HasPrefix(raw[pos:], "\r\n") {
			pos++
		}
		pos++
	}
	return pos
}
