package mcp

import (
	"encoding/json"
	"testing"
)

func TestParseToolCallResult(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantText string
		wantErr  bool
	}{
		{
			name:     "success flattens text content",
			raw:      `{"content":[{"type":"text","text":"hello "},{"type":"text","text":"world"}]}`,
			wantText: "hello world",
			wantErr:  false,
		},
		{
			name:     "isError surfaces content as error",
			raw:      `{"content":[{"type":"text","text":"file not found"}],"isError":true}`,
			wantText: "file not found",
			wantErr:  true,
		},
		{
			name:     "isError with empty content gets a default message",
			raw:      `{"content":[],"isError":true}`,
			wantText: "remote MCP tool reported an error",
			wantErr:  true,
		},
		{
			name:     "isError false is a normal result",
			raw:      `{"content":[{"type":"text","text":"ok"}],"isError":false}`,
			wantText: "ok",
			wantErr:  false,
		},
		{
			name:     "non-text content is skipped",
			raw:      `{"content":[{"type":"image","text":""},{"type":"text","text":"caption"}]}`,
			wantText: "caption",
			wantErr:  false,
		},
		{
			// What GitHub's get_file_contents answers.
			name:     "embedded resource text is kept",
			raw:      `{"content":[{"type":"text","text":"downloaded text file"},{"type":"resource","resource":{"uri":"repo://o/r/main.go","mimeType":"text/plain","text":"package main"}}]}`,
			wantText: "downloaded text file\npackage main",
		},
		{
			name: "content that is not text is named",
			raw: `{"content":[{"type":"image","data":"QUJD","mimeType":"image/png"},` +
				`{"type":"resource","resource":{"uri":"repo://o/r/logo.bin","mimeType":"application/x-bin","blob":"QUJD"}},` +
				`{"type":"resource_link","uri":"file:///tmp/report.txt","name":"report"},{"type":"text","text":"done"}]}`,
			wantText: "[image, mime=image/png, base64 bytes=4]\n" +
				"[blob resource repo://o/r/logo.bin, mime=application/x-bin, base64 bytes=4]\n" +
				"[resource link file:///tmp/report.txt]\ndone",
		},
		{
			name:     "undecodable result falls back to raw bytes",
			raw:      `not json`,
			wantText: "not json",
			wantErr:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text, err := parseToolCallResult(json.RawMessage(tc.raw))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if text != tc.wantText {
				t.Errorf("text = %q, want %q", text, tc.wantText)
			}
		})
	}
}
