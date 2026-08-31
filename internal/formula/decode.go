package formula

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

func DetectFormat(explicit, origin string) (SourceFormat, error) {
	switch strings.ToLower(strings.TrimSpace(explicit)) {
	case "json":
		return FormatJSON, nil
	case "yaml", "yml":
		return FormatYAML, nil
	case "":
	default:
		return "", domainError(CodeDecode, "format", "format must be yaml or json")
	}
	switch strings.ToLower(filepath.Ext(origin)) {
	case ".json":
		return FormatJSON, nil
	case ".yaml", ".yml":
		return FormatYAML, nil
	default:
		return "", domainError(CodeDecode, "format", "format is required for stdin or an unrecognized filename")
	}
}

func DecodeSource(data []byte, format SourceFormat, origin string) (SourceFormula, error) {
	if len(data) == 0 {
		return SourceFormula{}, domainError(CodeDecode, origin, "formula source is empty")
	}
	if len(data) > MaxSourceBytes {
		return SourceFormula{}, domainError(CodeLimitExceeded, origin, "formula source exceeds %d bytes", MaxSourceBytes)
	}
	jsonData := data
	switch format {
	case FormatJSON:
		if err := inspectJSON(data); err != nil {
			return SourceFormula{}, wrapDecode(origin, err)
		}
	case FormatYAML:
		converted, err := yamlToJSON(data)
		if err != nil {
			return SourceFormula{}, wrapDecode(origin, err)
		}
		jsonData = converted
	default:
		return SourceFormula{}, domainError(CodeDecode, "format", "unsupported format %q", format)
	}
	var source SourceFormula
	decoder := json.NewDecoder(bytes.NewReader(jsonData))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&source); err != nil {
		return SourceFormula{}, wrapDecode(origin, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return SourceFormula{}, domainError(CodeDecode, origin, "formula source contains trailing values")
	}
	source.Origin = origin
	return source, nil
}

func wrapDecode(origin string, err error) error {
	if err == nil {
		return nil
	}
	code := CodeDecode
	if strings.Contains(err.Error(), "unknown field") {
		code = CodeUnknownField
	}
	if strings.Contains(err.Error(), "depth") || strings.Contains(err.Error(), "node limit") {
		code = CodeLimitExceeded
	}
	return &Error{Code: code, Path: origin, Detail: err.Error(), Err: err}
}

func inspectJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	nodes := 0
	if err := consumeJSON(decoder, 1, &nodes); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values")
		}
		return err
	}
	return nil
}

func consumeJSON(decoder *json.Decoder, depth int, nodes *int) error {
	if depth > MaxDocumentDepth {
		return fmt.Errorf("document depth exceeds %d", MaxDocumentDepth)
	}
	*nodes++
	if *nodes > MaxDocumentNodes {
		return fmt.Errorf("document node limit exceeds %d", MaxDocumentNodes)
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			*nodes++
			if *nodes > MaxDocumentNodes {
				return fmt.Errorf("document node limit exceeds %d", MaxDocumentNodes)
			}
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("object key is not a string")
			}
			if _, duplicate := seen[key]; duplicate {
				return fmt.Errorf("duplicate JSON field %q", key)
			}
			seen[key] = struct{}{}
			if err := consumeJSON(decoder, depth+1, nodes); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim('}') {
			return fmt.Errorf("unterminated JSON object")
		}
	case '[':
		for decoder.More() {
			if err := consumeJSON(decoder, depth+1, nodes); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim(']') {
			return fmt.Errorf("unterminated JSON array")
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
	return nil
}

func yamlToJSON(data []byte) ([]byte, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	var trailing yaml.Node
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple YAML documents are forbidden")
		}
		return nil, err
	}
	nodes := 0
	value, err := convertYAMLNode(&document, 1, &nodes)
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func convertYAMLNode(node *yaml.Node, depth int, nodes *int) (any, error) {
	if node == nil {
		return nil, fmt.Errorf("empty YAML node")
	}
	if depth > MaxDocumentDepth {
		return nil, fmt.Errorf("document depth exceeds %d", MaxDocumentDepth)
	}
	*nodes++
	if *nodes > MaxDocumentNodes {
		return nil, fmt.Errorf("document node limit exceeds %d", MaxDocumentNodes)
	}
	if node.Anchor != "" || node.Alias != nil || node.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("YAML anchors and aliases are forbidden")
	}
	if node.Style&yaml.TaggedStyle != 0 || strings.HasPrefix(node.Tag, "!") && !strings.HasPrefix(node.Tag, "!!") {
		return nil, fmt.Errorf("custom YAML tags are forbidden")
	}
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) != 1 {
			return nil, fmt.Errorf("YAML document must contain one value")
		}
		return convertYAMLNode(node.Content[0], depth+1, nodes)
	case yaml.MappingNode:
		if len(node.Content)%2 != 0 {
			return nil, fmt.Errorf("invalid YAML mapping")
		}
		output := make(map[string]any, len(node.Content)/2)
		for index := 0; index < len(node.Content); index += 2 {
			*nodes++
			if *nodes > MaxDocumentNodes {
				return nil, fmt.Errorf("document node limit exceeds %d", MaxDocumentNodes)
			}
			keyNode := node.Content[index]
			if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
				return nil, fmt.Errorf("YAML mapping keys must be strings")
			}
			if keyNode.Value == "<<" {
				return nil, fmt.Errorf("YAML merge keys are forbidden")
			}
			if _, duplicate := output[keyNode.Value]; duplicate {
				return nil, fmt.Errorf("duplicate YAML field %q", keyNode.Value)
			}
			value, err := convertYAMLNode(node.Content[index+1], depth+1, nodes)
			if err != nil {
				return nil, err
			}
			output[keyNode.Value] = value
		}
		return output, nil
	case yaml.SequenceNode:
		output := make([]any, len(node.Content))
		for index, child := range node.Content {
			value, err := convertYAMLNode(child, depth+1, nodes)
			if err != nil {
				return nil, err
			}
			output[index] = value
		}
		return output, nil
	case yaml.ScalarNode:
		switch node.Tag {
		case "!!str":
			return node.Value, nil
		case "!!bool":
			value, err := strconv.ParseBool(node.Value)
			if err != nil {
				return nil, fmt.Errorf("invalid YAML boolean")
			}
			return value, nil
		case "!!int":
			value, err := strconv.ParseInt(node.Value, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("YAML integers must be signed 64-bit base-10 values")
			}
			return value, nil
		case "!!null":
			return nil, nil
		case "!!float", "!!timestamp":
			return nil, fmt.Errorf("YAML floats and timestamps are forbidden")
		default:
			return nil, fmt.Errorf("YAML scalar tag %q is forbidden", node.Tag)
		}
	default:
		return nil, fmt.Errorf("unsupported YAML node kind %d", node.Kind)
	}
}
