package fastconf

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
	"github.com/fastabc/fastconf/internal/fcerr"
	"github.com/fastabc/fastconf/internal/secret"
	"go.yaml.in/yaml/v3"
)

// Format names a configuration encoding. State.Dump accepts JSON, YAML and TOML;
// WithDecodeFormat accepts JSON and YAML. The zero value is FormatUnspecified so
// an uninitialized Format never silently selects an unintended encoding.
type Format uint8

const (
	// FormatUnspecified is the zero value and must be replaced with an explicit Format.
	FormatUnspecified Format = iota
	// JSON: Dump emits indented JSON; WithDecodeFormat (the default) decodes *T
	// through encoding/json and json struct tags.
	JSON
	// YAML: Dump emits deterministic YAML with map keys sorted
	// lexicographically; WithDecodeFormat decodes *T through yaml struct tags.
	YAML
	// TOML: Dump emits canonical TOML via BurntSushi/toml.
	TOML
)

// String reports the format's lowercase token.
func (f Format) String() string {
	switch f {
	case FormatUnspecified:
		return "unspecified"
	case YAML:
		return "yaml"
	case JSON:
		return "json"
	case TOML:
		return "toml"
	default:
		return fmt.Sprintf("format(%d)", uint8(f))
	}
}

// dumpState encodes a deterministically ordered diagnostic tree, masking
// secrets when redactor is non-nil and emitting plaintext otherwise.
func dumpState[T any](s *State[T], format Format, redactor secret.Redactor) ([]byte, error) {
	tree, err := s.viewTree(redactor)
	if err != nil {
		return nil, fmt.Errorf("%w: dump %s: %w", fcerr.ErrDecode, format, err)
	}
	if tree == nil {
		tree = map[string]any{}
	}
	switch format {
	case JSON:
		b, err := json.MarshalIndent(tree, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("%w: dump %s: %w", fcerr.ErrDecode, format, err)
		}
		return b, nil
	case TOML:
		var buf bytes.Buffer
		value, err := tomlValue("", tree)
		if err != nil {
			return nil, fmt.Errorf("%w: dump %s: %w", fcerr.ErrDecode, format, err)
		}
		if err := toml.NewEncoder(&buf).Encode(value); err != nil {
			return nil, fmt.Errorf("%w: dump %s: %w", fcerr.ErrDecode, format, err)
		}
		return buf.Bytes(), nil
	case YAML:
		node, err := sortedYAMLNode(tree)
		if err != nil {
			return nil, fmt.Errorf("%w: dump %s: %w", fcerr.ErrDecode, format, err)
		}
		b, err := yaml.Marshal(node)
		if err != nil {
			return nil, fmt.Errorf("%w: dump %s: %w", fcerr.ErrDecode, format, err)
		}
		return b, nil
	default:
		// Format is an open uint8; reject values outside the enum.
		return nil, fmt.Errorf("%w: unknown Format %s", fcerr.ErrFastConf, format)
	}
}

type tomlNumber json.Number

func (n tomlNumber) MarshalTOML() ([]byte, error) {
	value := json.Number(n)
	if strings.ContainsAny(string(n), ".eE") {
		if _, err := value.Float64(); err != nil {
			return nil, err
		}
	} else if _, err := value.Int64(); err != nil {
		return nil, err
	}
	return []byte(n), nil
}

// tomlValue converts JSON numbers and rejects array nulls with their path.
// Map nulls are omitted, matching the TOML encoder's treatment of nil values.
func tomlValue(path string, value any) (any, error) {
	switch v := value.(type) {
	case nil:
		return nil, fmt.Errorf("cannot encode null at %s", path)
	case json.Number:
		return tomlNumber(v), nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			if item == nil {
				continue
			}
			child := k
			if path != "" {
				child = path + "." + k
			}
			converted, err := tomlValue(child, item)
			if err != nil {
				return nil, err
			}
			out[k] = converted
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			converted, err := tomlValue(fmt.Sprintf("%s[%d]", path, i), item)
			if err != nil {
				return nil, err
			}
			out[i] = converted
		}
		return out, nil
	default:
		return value, nil
	}
}

// sortedYAMLNode converts a JSON-shaped tree into a yaml.Node with keys in
// lexicographic order, preserving JSON numbers and null containers. Dump and
// the YAML decode bridge (encodeBridgeInput) both use it.
func sortedYAMLNode(v any) (*yaml.Node, error) {
	switch t := v.(type) {
	case json.Number:
		tag := "!!int"
		if strings.ContainsAny(t.String(), ".eE") {
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: t.String()}, nil
	case map[string]any:
		if t == nil {
			return sortedYAMLNode(nil)
		}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		node := &yaml.Node{Kind: yaml.MappingNode}
		for _, k := range keys {
			child, err := sortedYAMLNode(t[k])
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k},
				child,
			)
		}
		return node, nil
	case []any:
		if t == nil {
			return sortedYAMLNode(nil)
		}
		node := &yaml.Node{Kind: yaml.SequenceNode}
		for _, e := range t {
			child, err := sortedYAMLNode(e)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, child)
		}
		return node, nil
	default:
		n := &yaml.Node{}
		err := n.Encode(v)
		return n, err
	}
}

// jsonBufPool reuses bridge buffers up to 64 KiB; larger buffers are left to GC
// so a large reload does not pin peak memory.
var jsonBufPool = sync.Pool{
	New: func() any {
		buf := bytes.NewBuffer(make([]byte, 0, 4096))
		return buf
	},
}

const jsonBufRetainMax = 64 * 1024

// bridgeInput owns the bridge bytes for one pipeline decode, including a
// possible strict-to-loose retry. JSON buffers return to the bounded pool.
type bridgeInput struct {
	data   []byte
	buffer *bytes.Buffer
	yaml   bool
}

func encodeBridgeInput(m map[string]any, yamlBridge bool) (bridgeInput, error) {
	if yamlBridge {
		node, err := sortedYAMLNode(m)
		if err != nil {
			return bridgeInput{}, err
		}
		data, err := yaml.Marshal(node)
		return bridgeInput{data: data, yaml: true}, err
	}
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	input := bridgeInput{buffer: buf}
	if err := json.NewEncoder(buf).Encode(m); err != nil {
		input.release()
		return bridgeInput{}, err
	}
	input.data = buf.Bytes()
	return input, nil
}

func (e bridgeInput) release() {
	if e.buffer != nil && e.buffer.Cap() <= jsonBufRetainMax {
		jsonBufPool.Put(e.buffer)
	}
}

func (e bridgeInput) decode(target any, rejectUnknownFields bool) error {
	if e.yaml {
		dec := yaml.NewDecoder(bytes.NewReader(e.data))
		dec.KnownFields(rejectUnknownFields)
		if err := dec.Decode(target); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(e.data))
	dec.UseNumber()
	if rejectUnknownFields {
		dec.DisallowUnknownFields()
	}
	return dec.Decode(target)
}

// hasUnknownFieldDiagnostic recognizes an unknown key even if YAML also reports other errors.
func hasUnknownFieldDiagnostic(err error) bool {
	if err == nil {
		return false
	}
	if strings.HasPrefix(err.Error(), "json: unknown field ") {
		return true
	}
	var te *yaml.TypeError
	if errors.As(err, &te) {
		for _, msg := range te.Errors {
			if strings.Contains(msg, "not found in type") {
				return true
			}
		}
	}
	return false
}

// hashTypedValue uses the same field rules as the decode bridge. Both encoders
// sort map keys; custom marshalers are responsible for deterministic output.
func hashTypedValue[T any](v *T, yamlBridge bool) ([32]byte, error) {
	if yamlBridge {
		buf, err := yaml.Marshal(v)
		if err != nil {
			return [32]byte{}, err
		}
		return sha256.Sum256(buf), nil
	}
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	err := json.NewEncoder(buf).Encode(v)
	if err != nil {
		if buf.Cap() <= jsonBufRetainMax {
			jsonBufPool.Put(buf)
		}
		return [32]byte{}, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	sum := sha256.Sum256(b)
	if buf.Cap() <= jsonBufRetainMax {
		jsonBufPool.Put(buf)
	}
	return sum, nil
}

// encodeJSONTree copies a value into an independent JSON-shaped tree,
// materializing pointers and structs using JSON field names. Snapshots and
// override layers share this conversion, which preserves JSON numbers and
// reports serialization failures; a nil input yields a nil map.
func encodeJSONTree(v any) (map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	buf, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(buf))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}
