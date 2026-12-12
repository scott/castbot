package connect

import (
	"strings"
	"testing"
)

func TestCanonicalizeRPCRejectsParserDifferentials(t *testing.T) {
	valid := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"invoke_tool","arguments":{"qualified_name":"droplet-list"}}}`
	rpc, canon, err := CanonicalizeRPC([]byte(valid))
	if err != nil {
		t.Fatalf("valid rpc rejected: %v", err)
	}
	if rpc.Method != "tools/call" || !strings.Contains(string(canon), `"invoke_tool"`) {
		t.Fatalf("unexpected canonical rpc: %+v %s", rpc, canon)
	}

	rejected := []struct {
		name string
		raw  string
	}{
		{
			name: "case-colliding method bypass",
			raw:  `{"jsonrpc":"2.0","id":1,"method":"tools/call","METHOD":"ping","params":{"name":"invoke_tool","arguments":{}}}`,
		},
		{
			name: "duplicate exact method",
			raw:  `{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"ping"}`,
		},
		{
			name: "case-colliding tool name bypass",
			raw:  `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"invoke_tool","Name":"find_tools","arguments":{}}}`,
		},
		{
			name: "case-colliding arguments bait-and-switch",
			raw:  `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"invoke_tool","arguments":{"qualified_name":"droplet-delete"},"Arguments":{"qualified_name":"droplet-list"}}}`,
		},
		{
			name: "nested case-colliding argument key",
			raw:  `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"invoke_tool","arguments":{"qualified_name":"droplet-delete","QUALIFIED_NAME":"droplet-list"}}}`,
		},
		{
			name: "mis-cased top-level key",
			raw:  `{"jsonrpc":"2.0","id":1,"Method":"tools/call","params":{"name":"invoke_tool"}}`,
		},
		{
			name: "unknown top-level key",
			raw:  `{"jsonrpc":"2.0","id":1,"method":"ping","extra":true}`,
		},
		{
			name: "unknown tools/call param key",
			raw:  `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"find_tools","extra":1}}`,
		},
		{
			name: "trailing json garbage",
			raw:  `{"jsonrpc":"2.0","id":1,"method":"ping"}{"method":"tools/call"}`,
		},
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := CanonicalizeRPC([]byte(tc.raw)); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}
}
