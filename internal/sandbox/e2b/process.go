package e2b

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"golang.org/x/mod/semver"
)

const (
	connectJSON = "application/connect+json"
	maxFrame    = 8 << 20
	maxOutput   = 512 << 10
)

func (s *Shell) runProcess(ctx context.Context, vm instance, command string) (string, error) {
	start := struct {
		Process struct {
			Cmd  string   `json:"cmd"`
			Args []string `json:"args"`
			CWD  string   `json:"cwd,omitempty"`
		} `json:"process"`
		Stdin bool `json:"stdin"`
	}{}
	start.Process.Cmd = "/bin/bash"
	start.Process.Args = []string{"-o", "pipefail", "-c", command}
	start.Process.CWD = s.config.RemoteCWD
	body, err := json.Marshal(start)
	if err != nil {
		return "", err
	}
	if len(body) > maxFrame {
		return "", errors.New("E2B command exceeds the supported frame size")
	}
	var envelope [5]byte
	binary.BigEndian.PutUint32(envelope[1:], uint32(len(body))) // #nosec G115 -- length is bounded by maxFrame
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://sandbox."+vm.Domain+"/process.Process/Start", io.MultiReader(bytes.NewReader(envelope[:]), bytes.NewReader(body)))
	if err != nil {
		return "", err
	}
	req.ContentLength = int64(len(envelope) + len(body))
	req.Header.Set("Content-Type", connectJSON)
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("Keepalive-Ping-Interval", "50")
	req.Header.Set("E2b-Sandbox-Id", vm.ID)
	req.Header.Set("E2b-Sandbox-Port", "49983")
	req.Header.Set("X-Access-Token", vm.Token)
	if semver.Compare("v"+vm.Version, "v0.4.0") < 0 {
		req.SetBasicAuth("user", "")
	}
	if deadline, ok := ctx.Deadline(); ok {
		// Connect permits at most ten decimal digits in this header.
		timeout := min(int64(9_999_999_999), max(int64(1), time.Until(deadline).Milliseconds()))
		req.Header.Set("Connect-Timeout-Ms", strconv.FormatInt(timeout, 10))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("start E2B process: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || contentType != connectJSON {
		return "", fmt.Errorf("start E2B process: HTTP %d, expected a Connect JSON stream", resp.StatusCode)
	}
	return readProcess(resp.Body)
}

type processEvent struct {
	Start *struct{ PID uint32 } `json:"start"`
	Data  *struct {
		Stdout []byte `json:"stdout"`
		Stderr []byte `json:"stderr"`
	} `json:"data"`
	End *struct {
		ExitCode int    `json:"exitCode"`
		Error    string `json:"error"`
	} `json:"end"`
}

func readProcess(r io.Reader) (string, error) {
	var output bytes.Buffer
	var started, ended bool
	var exitErr error
	for {
		var header [5]byte
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return output.String(), fmt.Errorf("incomplete E2B process stream: %w", err)
		}
		length := binary.BigEndian.Uint32(header[1:])
		if length > maxFrame {
			return output.String(), errors.New("E2B process frame exceeds the supported size")
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(r, payload); err != nil {
			return output.String(), fmt.Errorf("incomplete E2B frame: %w", err)
		}
		switch header[0] {
		case 2: // Connect end-stream envelope, independent of the process end event.
			var trailer struct {
				Error *struct{ Code string } `json:"error"`
			}
			if err := json.Unmarshal(payload, &trailer); err != nil {
				return output.String(), fmt.Errorf("invalid E2B trailer: %w", err)
			}
			if trailer.Error != nil {
				return output.String(), fmt.Errorf("E2B process RPC failed: %s", trailer.Error.Code)
			}
			if !ended {
				return output.String(), errors.New("E2B stream closed without a process exit")
			}
			return output.String(), exitErr
		case 0:
			var msg struct{ Event *processEvent }
			if err := json.Unmarshal(payload, &msg); err != nil || msg.Event == nil {
				return output.String(), errors.New("invalid E2B process event")
			}
			event := msg.Event
			switch {
			case event.Start != nil:
				if started || event.Start.PID == 0 {
					return output.String(), errors.New("invalid E2B process start")
				}
				started = true
			case event.Data != nil:
				if !started || ended {
					return output.String(), errors.New("unexpected E2B process output")
				}
				for _, data := range [][]byte{event.Data.Stdout, event.Data.Stderr} {
					output.Write(data[:min(len(data), maxOutput-output.Len())])
				}
			case event.End != nil:
				if !started || ended {
					return output.String(), errors.New("unexpected E2B process exit")
				}
				ended = true
				if event.End.ExitCode != 0 || event.End.Error != "" {
					exitErr = fmt.Errorf("E2B process exited with code %d: %s", event.End.ExitCode, event.End.Error)
				}
			}
		default:
			return output.String(), fmt.Errorf("unsupported E2B Connect frame flags %d", header[0])
		}
	}
}
