package connect

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const maxRPCDepth = 64

var errBadRPC = errors.New("bad rpc json")

// CanonicalizeRPC strictly validates a JSON-RPC request object, rejecting
// duplicate keys (including case-insensitive collisions at every nesting
// depth), unknown or mis-cased envelope keys, and trailing bytes. It returns
// the parsed RPC and re-marshaled canonical JSON bytes so policy checks,
// approval hashing, and upstream MCP servers always see identical fields.
func CanonicalizeRPC(raw []byte) (RPC, json.RawMessage, error) {
	val, err := decodeStrictJSON(raw)
	if err != nil {
		return RPC{}, nil, err
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return RPC{}, nil, errBadRPC
	}

	var rpc RPC
	out := map[string]any{}

	for k, v := range obj {
		switch k {
		case "jsonrpc":
			s, ok := v.(string)
			if !ok {
				return RPC{}, nil, errBadRPC
			}
			rpc.JSONRPC = s
			out["jsonrpc"] = s
		case "id":
			b, err := json.Marshal(v)
			if err != nil {
				return RPC{}, nil, errBadRPC
			}
			rpc.ID = json.RawMessage(b)
			out["id"] = v
		case "method":
			s, ok := v.(string)
			if !ok {
				return RPC{}, nil, errBadRPC
			}
			rpc.Method = s
			out["method"] = s
		case "params":
			if v == nil {
				continue
			}
			pobj, ok := v.(map[string]any)
			if !ok {
				return RPC{}, nil, errBadRPC
			}
			out["params"] = pobj
		default:
			return RPC{}, nil, errBadRPC
		}
	}

	if pobj, ok := out["params"].(map[string]any); ok {
		if rpc.Method == "tools/call" {
			canonParams := map[string]any{}
			for k, v := range pobj {
				switch k {
				case "name":
					s, ok := v.(string)
					if !ok {
						return RPC{}, nil, errBadRPC
					}
					canonParams["name"] = s
				case "arguments":
					if v == nil {
						canonParams["arguments"] = map[string]any{}
						continue
					}
					amap, ok := v.(map[string]any)
					if !ok {
						return RPC{}, nil, errBadRPC
					}
					canonParams["arguments"] = amap
				case "_meta":
					if v == nil {
						continue
					}
					mmap, ok := v.(map[string]any)
					if !ok {
						return RPC{}, nil, errBadRPC
					}
					canonParams["_meta"] = mmap
				default:
					return RPC{}, nil, errBadRPC
				}
			}
			out["params"] = canonParams
			pobj = canonParams
		}
		pb, err := json.Marshal(pobj)
		if err != nil {
			return RPC{}, nil, errBadRPC
		}
		rpc.Params = json.RawMessage(pb)
	}

	canon, err := json.Marshal(out)
	if err != nil {
		return RPC{}, nil, errBadRPC
	}
	return rpc, json.RawMessage(canon), nil
}

func decodeStrictJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	val, err := parseStrictValue(dec, 0)
	if err != nil {
		return nil, err
	}
	// Reject any trailing tokens after the root value.
	if _, err := dec.Token(); err != io.EOF {
		return nil, errBadRPC
	}
	return val, nil
}

func parseStrictValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxRPCDepth {
		return nil, errBadRPC
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, errBadRPC
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		m := map[string]any{}
		seen := map[string]struct{}{}
		for dec.More() {
			ktok, err := dec.Token()
			if err != nil {
				return nil, errBadRPC
			}
			key, ok := ktok.(string)
			if !ok {
				return nil, errBadRPC
			}
			fold := strings.ToLower(key)
			if _, dup := seen[fold]; dup {
				return nil, errBadRPC
			}
			seen[fold] = struct{}{}
			val, err := parseStrictValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			m[key] = val
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errBadRPC
		}
		return m, nil
	case '[':
		arr := []any{}
		for dec.More() {
			val, err := parseStrictValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errBadRPC
		}
		return arr, nil
	default:
		return nil, errBadRPC
	}
}
