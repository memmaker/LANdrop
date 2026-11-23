package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMCPPeersFanOut: tools register, an empty target list means this
// machine, this machine's name works in the list, and unknown names fail.
func TestMCPPeersFanOut(t *testing.T) {
	self.Name = "Me"
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := newMCPServer().Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(tool string, args map[string]any) (peersOut[json.RawMessage], bool) {
		r, err := c.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		var out peersOut[json.RawMessage]
		b, _ := json.Marshal(r.StructuredContent)
		json.Unmarshal(b, &out)
		return out, r.IsError
	}
	if out, bad := call("disk_free", map[string]any{}); bad || len(out.Results) != 1 || out.Results[0].Peer != "Me" {
		t.Fatalf("empty peers: %+v", out)
	}
	if out, bad := call("disk_free", map[string]any{"peers": []string{"Me", "Me"}}); bad || len(out.Results) != 2 {
		t.Fatalf("self twice: %+v", out)
	}
	if _, bad := call("disk_free", map[string]any{"peers": []string{"Nobody"}}); !bad {
		t.Fatal("unknown peer accepted")
	}
	mu.Lock()
	peers["listed"] = &peer{beacon: beacon{ID: "listed", Name: "Listed"}, Addr: "10.0.0.9", Link: linkWired}
	mu.Unlock()
	defer func() { mu.Lock(); delete(peers, "listed"); mu.Unlock() }()
	r, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "list_peers", Arguments: map[string]any{}})
	if err != nil || r.IsError {
		t.Fatalf("list_peers: %v %+v", err, r) // the output schema must match what the tool returns
	}
	if _, bad := call("exec", map[string]any{"peers": []string{"Me"}, "line": "true"}); !bad {
		t.Fatal("remote-only tool accepted this machine")
	}
}
