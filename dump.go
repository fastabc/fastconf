package fastconf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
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
		return nil, err
	}
	if tree == nil {
		tree = map[string]any{}
	}
	switch format {
	case JSON:
		return json.MarshalIndent(tree, "", "  ")
	case TOML:
		var buf bytes.Buffer
		value, err := tomlValue("", tree)
		if err != nil {
			return nil, err
		}
		if err := toml.NewEncoder(&buf).Encode(value); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	case YAML:
		node, err := sortedYAMLNode(tree)
		if err != nil {
			return nil, err
		}
		return yaml.Marshal(node)
	default:
		// Format is an open uint8; reject values outside the enum.
		return nil, fmt.Errorf("fastconf: unknown Format %s", format)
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
		return nil, fmt.Errorf("toml: cannot encode null at %s", path)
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
