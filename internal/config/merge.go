package config

import (
	"fmt"

	"go.yaml.in/yaml/v3"
)

// parseRoot parses one YAML document and returns its root mapping. An empty
// document gives nil.
func parseRoot(data []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return nil, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: the top level must be a mapping", root.Line)
	}
	return root, nil
}

// mergeNodes merges src into dst and returns the result: mappings merge key
// by key, anything else (scalars, lists) is replaced by src. A null in src
// never overrides a value dst already has: "cleanup:" with its children
// commented out is a key with a null value, and it must not switch the disk
// protection off in silence. A null for a key dst lacks is still appended,
// so that an empty repo definition keeps failing.
func mergeNodes(dst, src *yaml.Node) *yaml.Node {
	if src == nil {
		return dst
	}
	if dst == nil || dst.Kind != yaml.MappingNode || src.Kind != yaml.MappingNode {
		return src
	}
	for i := 0; i+1 < len(src.Content); i += 2 {
		key, value := src.Content[i], src.Content[i+1]
		j := mapIndex(dst, key.Value)
		switch {
		case j < 0:
			dst.Content = append(dst.Content, key, value)
		case isNull(value):
		default:
			dst.Content[j+1] = mergeNodes(dst.Content[j+1], value)
		}
	}
	return dst
}

// isNull reports whether n is a null scalar: "~", "null" or nothing at all.
func isNull(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// mapIndex returns the index of the key node in m.Content, or -1.
func mapIndex(m *yaml.Node, key string) int {
	if m == nil || m.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// mapGet returns the value node of key, or nil.
func mapGet(m *yaml.Node, key string) *yaml.Node {
	if i := mapIndex(m, key); i >= 0 {
		return m.Content[i+1]
	}
	return nil
}

// mapDelete removes key and its value.
func mapDelete(m *yaml.Node, key string) {
	if i := mapIndex(m, key); i >= 0 {
		m.Content = append(m.Content[:i], m.Content[i+2:]...)
	}
}
