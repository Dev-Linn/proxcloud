package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Use a wire fixture because the SDK's server refuses to advertise invalid schemas.
func TestToolSchemaUpstream(_ *testing.T) {
	if len(os.Args) != 5 || os.Args[2] != "--" {
		return
	}
	fixture, cursorFile := os.Args[3], os.Args[4]
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for {
		var req struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Cursor string
			}
		}
		if err := dec.Decode(&req); err != nil {
			if err == io.EOF {
				os.Exit(0) // Keep the Go test harness output off the protocol stream.
			}
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if req.ID == nil { // notification
			continue
		}
		response := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		var result, rpcError string
		lastPage := false
		switch req.Method {
		case "server/discover":
			// This fixture speaks the legacy initialize protocol.
			rpcError = `{"code":-32601,"message":"Method not found"}`
		case "initialize":
			result = `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},` +
				`"serverInfo":{"name":"fixture","version":"1"}}`
		case "tools/list":
			lastPage = true
			switch {
			case fixture == "missing":
				result = `{"tools":[{"name":"example"}]}`
			case fixture == "valid":
				result = `{"tools":[{"name":"example","inputSchema":{"type":"object",` +
					`"properties":{"message":{"type":"string"}},"required":["message"]}}]}`
			case fixture == "valid_later_page" && req.Params.Cursor == "next":
				if err := os.WriteFile(cursorFile, []byte(req.Params.Cursor), 0o600); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(1)
				}
				result = `{"tools":[{"name":"second",` +
					`"inputSchema":{"type":"object","additionalProperties":false}}]}`
			case fixture == "error_later_page" && req.Params.Cursor == "next":
				rpcError = `{"code":-32603,"message":"continuation page unavailable"}`
			case req.Params.Cursor == "" && strings.HasSuffix(fixture, "_later_page"):
				lastPage = false
				result = `{"tools":[{"name":"example","inputSchema":{"type":"object"}}],` +
					`"nextCursor":"next"}`
			case fixture == "invalid" || (fixture == "invalid_later_page" && req.Params.Cursor == "next"):
				result = `{"tools":[{"name":"invalid","inputSchema":{"type":"string"}}]}`
			default:
				fmt.Fprintf(os.Stderr, "unexpected fixture %q or cursor %q\n",
					fixture, req.Params.Cursor)
				os.Exit(1)
			}
		default:
			fmt.Fprintf(os.Stderr, "unexpected request: %s\n", req.Method)
			os.Exit(1)
		}
		if rpcError != "" {
			response["error"] = json.RawMessage(rpcError)
		} else {
			response["result"] = json.RawMessage(result)
		}
		if err := enc.Encode(response); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if lastPage {
			os.Exit(0) // A successful gateway connection does not close the upstream's stdin.
		}
	}
}

func TestGatewayToolSchemas(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	oldBinPath := binPath
	t.Cleanup(func() { binPath = oldBinPath })
	const schemaError = `tool invalid: input schema must have type "object"`
	for _, tc := range []struct {
		name        string
		wantSchemas string
		wantErr     string
	}{
		{name: "missing", wantSchemas: `{"filesystem-example":{"type":"object"}}`},
		{name: "valid", wantSchemas: `{"filesystem-example":{"type":"object",` +
			`"properties":{"message":{"type":"string"}},"required":["message"]}}`},
		{name: "valid_later_page", wantSchemas: `{"filesystem-example":{"type":"object"},` +
			`"filesystem-second":{"type":"object","additionalProperties":false}}`},
		{name: "invalid", wantErr: schemaError},
		{name: "invalid_later_page", wantErr: schemaError},
		{name: "error_later_page", wantErr: "continuation page unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binPath = t.TempDir()
			const command = "mcp-server-filesystem"
			script := fmt.Sprintf("#!/bin/sh\n"+
				"exec '%s' -test.run='^TestToolSchemaUpstream$' -- %s \"$0.cursor\"\n",
				strings.ReplaceAll(exe, "'", "'\"'\"'"), tc.name)
			if err := os.WriteFile(filepath.Join(binPath, command), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			check := func(t *testing.T, err error) {
				t.Helper()
				if tc.wantErr == "" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					if tc.wantErr == schemaError {
						t.Fatalf("want a named schema rejection, got %v", err)
					}
					t.Fatalf("want upstream error %q, got %v", tc.wantErr, err)
				}
			}
			t.Run("pull", func(t *testing.T) {
				check(t, pull([]string{"filesystem"}))
				if tc.name == "valid_later_page" {
					cursor, err := os.ReadFile(filepath.Join(binPath, command+".cursor"))
					if err != nil || string(cursor) != "next" {
						t.Fatalf("pull did not request cursor next: got %q (%v)", cursor, err)
					}
				}
			})
			t.Run("connect", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				gw := mcp.NewServer(&mcp.Implementation{Name: "gw"}, nil)
				u := upstream{prefix: "filesystem", e: entry{Cmd: []string{command}}}
				check(t, connect(ctx, gw, u))
				if tc.wantErr != "" {
					return
				}
				ct, st := mcp.NewInMemoryTransports()
				ss, err := gw.Connect(ctx, st, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer ss.Close()
				client := mcp.NewClient(&mcp.Implementation{Name: "consumer"}, nil)
				cs, err := client.Connect(ctx, ct, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer cs.Close()
				lt, err := cs.ListTools(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				var want map[string]any
				if err := json.Unmarshal([]byte(tc.wantSchemas), &want); err != nil {
					t.Fatal(err)
				}
				got := make(map[string]any, len(lt.Tools))
				for _, tool := range lt.Tools {
					got[tool.Name] = tool.InputSchema
				}
				if len(lt.Tools) != len(want) || !reflect.DeepEqual(got, want) {
					t.Errorf("advertised schemas = %v, want %v", got, want)
				}
			})
		})
	}
}
