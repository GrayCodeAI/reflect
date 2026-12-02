package e2b

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestProcessOutputBoundAndFraming(t *testing.T) {
	raw := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), maxOutput+27))
	data := frame(0, started) + frame(0, `{"event":{"data":{"stdout":"`+raw+`"}}}`) +
		frame(0, `{"event":{"end":{"exitCode":9}}}`) + frame(2, `{}`)
	out, err := readProcess(strings.NewReader(data))
	if len(out) != maxOutput || err == nil || !strings.Contains(err.Error(), "code 9") {
		t.Fatalf("bounded output lost process state: bytes=%d err=%v", len(out), err)
	}
	for _, malformed := range []string{
		frame(0, `{"event":{"data":{"stdout":"aGk="}}}`),
		frame(0, started) + frame(0, `{"event":{"data":{"stdout":"%%%!"}}}`),
		frame(0, started) + frame(0, `{"event":{"end":{}}}`),
		frame(1, `{}`), string([]byte{0, 0xFF, 0xFF, 0xFF, 0xFF}),
	} {
		if _, err := readProcess(strings.NewReader(malformed)); err == nil {
			t.Fatalf("accepted malformed stream: %q", malformed)
		}
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func frame(flags byte, payload string) string {
	var header [5]byte
	header[0] = flags
	binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
	return string(header[:]) + payload
}

const (
	created = `{"sandboxID":"stub-123","envdVersion":"0.4.0","envdAccessToken":"instance-access","domain":"e2b.app"}`
	started = `{"event":{"start":{"pid":17}}}`
)

func response(code int, mimeType, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {mimeType}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestRunProtocolAndCredentialIsolation(t *testing.T) {
	t.Setenv("E2B_API_KEY", "cloud-key")
	s, err := New(Config{Template: "project-template", RemoteCWD: "/srv/project", TimeoutSeconds: 45})
	if err != nil {
		t.Fatal(err)
	}
	const workspace = "/local/workspace/never-sent"
	const command = "printf 'example\n'"
	var calls []string
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		if bytes.Contains(body, []byte(workspace)) || bytes.Contains(body, []byte("cloud-key")) {
			t.Fatal("request contains a local workspace or account credential in the payload")
		}
		switch len(calls) {
		case 1:
			if r.URL.String() != api+"/v2/sandboxes" || r.Method != "POST" || r.Header.Get("X-API-KEY") != "cloud-key" ||
				r.Header.Get("Idempotency-Key") == "" || r.Header.Get("X-Access-Token") != "" || string(body) != `{"templateID":"project-template","timeout":45}` {
				t.Fatalf("unexpected creation request %s %s", r.URL, body)
			}
			return response(201, "application/json", created), nil
		case 2:
			if r.URL.String() != "https://sandbox.e2b.app/process.Process/Start" || r.Method != "POST" || r.Header.Get("X-API-Key") != "" ||
				r.Header.Get("X-Access-Token") != "instance-access" || r.Header.Get("E2b-Sandbox-Id") != "stub-123" ||
				r.Header.Get("E2b-Sandbox-Port") != "49983" || r.Header.Get("Content-Type") != connectJSON || r.Header.Get("Connect-Protocol-Version") != "1" ||
				r.Header.Get("Authorization") != "" || len(body) < 5 || body[0] != 0 || int(binary.BigEndian.Uint32(body[1:5])) != len(body)-5 {
				t.Fatal("unexpected envd request envelope or credentials")
			}
			var msg struct {
				Process struct {
					Cmd, CWD string
					Args     []string
				}
				Stdin *bool
			}
			if err := json.Unmarshal(body[5:], &msg); err != nil || msg.Process.Cmd != "/bin/bash" || msg.Process.CWD != "/srv/project" ||
				strings.Join(msg.Process.Args, "|") != "-o|pipefail|-c|"+command || msg.Stdin == nil || *msg.Stdin {
				t.Fatalf("invalid StartRequest: %s", body[5:])
			}
			stream := frame(0, started) + frame(0, `{"event":{"keepalive":{}}}`) + frame(0, `{"event":{"data":{"stdout":"aGk="}}}`) +
				frame(0, `{"event":{"data":{"stderr":"IQ=="}}}`) + frame(0, `{"event":{"end":{"exited":true}}}`) + frame(2, `{}`)
			return response(200, connectJSON, stream), nil
		case 3:
			if r.Method != "DELETE" || r.URL.String() != api+"/sandboxes/stub-123" || r.Header.Get("X-API-KEY") != "cloud-key" || r.Header.Get("X-Access-Token") != "" {
				t.Fatal("invalid sandbox cleanup")
			}
			return response(204, "", ""), nil
		}
		t.Fatal("unexpected request")
		return nil, nil
	})
	output, err := s.Run(t.Context(), workspace, command)
	if err != nil || output != "hi!" || len(calls) != 3 {
		t.Fatalf("output=%q err=%v calls=%v", output, err, calls)
	}
}

func TestRunFailureAndCleanup(t *testing.T) {
	t.Setenv("E2B_API_KEY", "cloud-key")
	for _, tc := range []struct {
		name, creation, stream, want            string
		createStatus, processStatus, killStatus int
		cancel                                  bool
		wantCalls                               int
	}{
		{"bad API key", "cloud-key", "", "HTTP 401", 401, 0, 0, false, 1},
		{"missing token", `{"sandboxID":"stub-123"}`, "", "no envd access token", 201, 0, 204, false, 2},
		{"untrusted domain", strings.Replace(created, "e2b.app", "other.example", 1), "", "unsupported hosted sandbox domain", 201, 0, 204, false, 2},
		{"environments unavailable", created, "", "HTTP 502", 201, 502, 204, false, 3},
		{"nonzero exit", created, frame(0, started) + frame(0, `{"event":{"end":{"exitCode":3,"exited":true}}}`) + frame(2, `{}`), "code 3", 201, 200, 404, false, 3},
		{"RPC error", created, frame(2, `{"error":{"code":"permission_denied"}}`), "permission_denied", 201, 200, 204, false, 3},
		{"dropped stream", created, frame(0, started), "incomplete E2B process stream", 201, 200, 204, false, 3},
		{"no process end", created, frame(0, started) + frame(2, `{}`), "without a process exit", 201, 200, 204, false, 3},
		{"cancelled", created, "", "context canceled", 201, 200, 204, true, 3},
		{"cleanup failed", created, frame(0, started) + frame(0, `{"event":{"end":{}}}`) + frame(2, `{}`), "release E2B sandbox stub-123: HTTP 503", 201, 200, 503, false, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := New(Config{})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				calls++
				switch {
				case r.Method == "DELETE":
					if r.Context().Err() != nil {
						t.Fatal("cleanup reused cancelled process context")
					}
					return response(tc.killStatus, "", ""), nil
				case r.URL.Path == "/v2/sandboxes":
					return response(tc.createStatus, "application/json", tc.creation), nil
				default:
					if tc.cancel {
						cancel()
						return nil, r.Context().Err()
					}
					return response(tc.processStatus, connectJSON, tc.stream), nil
				}
			})
			_, err = s.Run(ctx, "/unused", "pwd")
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "cloud-key") || calls != tc.wantCalls ||
				(tc.cancel && !errors.Is(err, context.Canceled)) {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}
