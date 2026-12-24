package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// MCPServer is an MCP server the client asks a session to use.
type MCPServer struct {
	Name string
	// Command, Args and Env start a stdio server.
	Command string
	Args    []string
	Env     map[string]string
	// Type ("http" or "sse"), URL and Headers reach a remote one.
	Type    string
	URL     string
	Headers map[string]string
}

// MCPLoader connects to server and returns its tools.
type MCPLoader func(ctx context.Context, server MCPServer) ([]tool.Tool, error)

// mcpConnectTimeout bounds connecting to one client-supplied server.
const mcpConnectTimeout = 15 * time.Second

// SetMCPLoader lets sessions use the MCP servers the client supplies. Without
// it the server advertises no remote transport and reports each supplied
// server as unavailable.
func (s *Server) SetMCPLoader(load MCPLoader) { s.loadMCP = load }

// UnmarshalJSON reads ACP v1's McpServer, whose env and headers are lists.
func (m *MCPServer) UnmarshalJSON(data []byte) error {
	type pair struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	var wire struct {
		Type    string   `json:"type"`
		Name    string   `json:"name"`
		Command string   `json:"command"`
		Args    []string `json:"args"`
		Env     []pair   `json:"env"`
		URL     string   `json:"url"`
		Headers []pair   `json:"headers"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	toMap := func(pairs []pair) map[string]string {
		out := make(map[string]string, len(pairs))
		for _, p := range pairs {
			out[p.Name] = p.Value
		}
		return out
	}
	*m = MCPServer{
		Name: wire.Name, Command: wire.Command, Args: wire.Args, Env: toMap(wire.Env),
		Type: wire.Type, URL: wire.URL, Headers: toMap(wire.Headers),
	}
	return nil
}

func (m MCPServer) valid() error {
	switch {
	case m.Name == "":
		return fmt.Errorf("it has no name")
	case m.Type == "" || m.Type == "stdio":
		if m.Command == "" {
			return fmt.Errorf("it has no command")
		}
	case m.Type == "http" || m.Type == "sse":
		if m.URL == "" {
			return fmt.Errorf("it has no URL")
		}
	default:
		return fmt.Errorf("the %q transport is not supported", m.Type)
	}
	return nil
}

// addClientMCP registers the tools of the client's servers with sess and
// returns one line for each server that can't be used. The tools are external,
// so each call still asks for permission.
func (s *Server) addClientMCP(sess *engine.Session, servers []MCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	registry := sess.Tools().Registry()
	// Connections are shared by name across the process: loading a second
	// server under a configured one's name would close the configured one.
	taken := func(server string) bool {
		prefix := tool.MCPToolPrefix(server)
		for _, t := range registry.PrimaryTools() {
			if strings.HasPrefix(t.Name(), prefix) {
				return true
			}
		}
		return false
	}
	loaded := make([][]tool.Tool, len(servers))
	failed := make([]error, len(servers))
	var wg sync.WaitGroup
	seen := make(map[string]bool, len(servers))
	for i, server := range servers {
		prefix := tool.MCPToolPrefix(server.Name)
		switch err := server.valid(); {
		case err != nil:
			failed[i] = err
		case s.loadMCP == nil:
			failed[i] = fmt.Errorf("this Reflect profile does not use MCP servers")
		case seen[prefix] || taken(server.Name):
			failed[i] = fmt.Errorf("a server with this name is already in use")
		default:
			seen[prefix] = true
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(context.Background(), mcpConnectTimeout)
				defer cancel()
				loaded[i], failed[i] = s.loadMCP(ctx, server)
			})
		}
	}
	wg.Wait()
	var problems []string
	for i, server := range servers {
		for _, t := range loaded[i] {
			if err := registry.Register(t); err != nil && failed[i] == nil {
				failed[i] = err
			}
		}
		if failed[i] != nil {
			problems = append(problems, fmt.Sprintf("MCP server %q is not available: %v", server.Name, failed[i]))
		}
	}
	return problems
}

// reportMCP shows the user which of their servers the session lacks.
func (s *Server) reportMCP(sessionID string, problems []string) {
	if len(problems) == 0 {
		return
	}
	s.sessionUpdate(sessionID, textChunk("agent_message_chunk", strings.Join(problems, "\n")+"\n\n"))
}
