package formula

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type variableValue struct {
	definition protocol.FormulaVariableV1
	globalName string
	bound      bool
	raw        json.RawMessage
}

// renderPass distinguishes a render whose output will be rendered again from
// the one that produces final text.
//
// The runtime contract states the rule this implements: "Substitution is
// non-recursive: if a supplied string contains ${other}, those bytes remain
// literal data and are not evaluated again." Within one render that holds for
// free, because substituted bytes are written to the output and never
// re-scanned. Across the two renders a molecule actually has -- cook, then pour
// -- it does not hold for free: cook's output is pour's input, so any bytes
// that are data have to survive a second scan unchanged.
//
// A cooked proto is therefore not fully final text. It is final text plus the
// typed slots the contract says cooking may leave, which is why it is still
// written in the substitution language: literal `${` is escaped, and only a
// remaining declared slot is a live reference (nostrig-e3l).
type renderPass uint8

const (
	// renderIntermediate emits proto text, which pour renders again.
	renderIntermediate renderPass = iota
	// renderFinal emits text nothing renders again, and values, which are data
	// rather than templates in every pass.
	renderFinal
)

// escapeTemplate makes bytes survive one further render unchanged.
//
// Only `${` needs escaping: it is the sole interpolation opener, and `$${`
// consumes exactly one of the dollars it is given, so escaping the opener
// inside an already-escaped sequence still renders back to the original bytes.
func escapeTemplate(value string) string {
	return strings.ReplaceAll(value, "${", "$${")
}

// emit writes one rendered value in the form the pass requires.
func (pass renderPass) emit(output *strings.Builder, value string) {
	if pass == renderIntermediate {
		output.WriteString(escapeTemplate(value))
		return
	}
	output.WriteString(value)
}

func renderString(input string, variables map[string]variableValue, path string, pass renderPass) (string, error) {
	if !utf8.ValidString(input) {
		return "", domainError(CodeSubstitution, path, "template must be valid UTF-8")
	}
	var output strings.Builder
	for index := 0; index < len(input); {
		if strings.HasPrefix(input[index:], "$${") {
			// An escaped opener is literal data. The final render resolves it to
			// the `${` it stands for; an intermediate one keeps it escaped, so
			// the pour that follows resolves it exactly once.
			if pass == renderIntermediate {
				output.WriteString("$${")
			} else {
				output.WriteString("${")
			}
			index += 3
			continue
		}
		if strings.HasPrefix(input[index:], "${") {
			end := strings.IndexByte(input[index+2:], '}')
			if end < 0 {
				return "", domainError(CodeSubstitution, path, "unterminated substitution")
			}
			end += index + 2
			name := input[index+2 : end]
			if name == "" || strings.ContainsAny(name, "${}") {
				return "", domainError(CodeSubstitution, path, "invalid substitution name")
			}
			value, ok := variables[name]
			if !ok {
				return "", domainError(CodeSubstitution, path, "unknown variable %q", name)
			}
			if !value.bound {
				output.WriteString("${")
				output.WriteString(value.globalName)
				output.WriteByte('}')
			} else {
				rendered, err := scalarString(value.definition.Type, value.raw)
				if err != nil {
					return "", domainError(CodeVariableType, path, "variable %q cannot be used in a scalar template", name)
				}
				// A bound value is data: a `${` inside it names nothing and must
				// still name nothing after the next render.
				pass.emit(&output, rendered)
			}
			index = end + 1
			continue
		}
		output.WriteByte(input[index])
		index++
	}
	if output.Len() > protocol.MaxFormulaFieldBytes {
		return "", domainError(CodeLimitExceeded, path, "rendered field exceeds %d bytes", protocol.MaxFormulaFieldBytes)
	}
	return output.String(), nil
}

func renderList(input []string, variables map[string]variableValue, path string, pass renderPass) ([]string, error) {
	output := make([]string, 0, len(input))
	for index, item := range input {
		name, entire := entireVariable(item)
		if entire {
			value, ok := variables[name]
			if !ok {
				return nil, domainError(CodeSubstitution, fmt.Sprintf("%s[%d]", path, index), "unknown variable %q", name)
			}
			if value.definition.Type == protocol.FormulaVariableStringList {
				if !value.bound {
					output = append(output, "${"+value.globalName+"}")
					continue
				}
				var values []string
				if err := json.Unmarshal(value.raw, &values); err != nil {
					return nil, domainError(CodeVariableType, path, "variable %q is not a string list", name)
				}
				for _, expanded := range values {
					if pass == renderIntermediate {
						expanded = escapeTemplate(expanded)
					}
					output = append(output, expanded)
				}
				continue
			}
		}
		rendered, err := renderString(item, variables, fmt.Sprintf("%s[%d]", path, index), pass)
		if err != nil {
			return nil, err
		}
		output = append(output, rendered)
	}
	return output, nil
}

func entireVariable(input string) (string, bool) {
	if len(input) >= 4 && strings.HasPrefix(input, "${") && strings.HasSuffix(input, "}") && !strings.Contains(input[2:len(input)-1], "${") {
		return input[2 : len(input)-1], true
	}
	return "", false
}

func scalarString(variableType protocol.FormulaVariableType, raw json.RawMessage) (string, error) {
	switch variableType {
	case protocol.FormulaVariableString:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", err
		}
		return value, nil
	case protocol.FormulaVariableInteger:
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value json.Number
		if err := decoder.Decode(&value); err != nil {
			return "", err
		}
		integer, err := value.Int64()
		if err != nil {
			return "", err
		}
		return strconv.FormatInt(integer, 10), nil
	case protocol.FormulaVariableBoolean:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", err
		}
		return strconv.FormatBool(value), nil
	default:
		return "", fmt.Errorf("string-list variables require a whole list element")
	}
}

func transformBinding(raw json.RawMessage, variables map[string]variableValue, path string) (json.RawMessage, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, domainError(CodeVariableType, path, "binding must be valid JSON")
	}
	transformed, err := transformBindingValue(value, variables, path)
	if err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(transformed)
	if err != nil {
		return nil, err
	}
	return canonical, nil
}

func transformBindingValue(value any, variables map[string]variableValue, path string) (any, error) {
	switch typed := value.(type) {
	case string:
		if name, entire := entireVariable(typed); entire {
			variable, ok := variables[name]
			if !ok {
				return nil, domainError(CodeSubstitution, path, "unknown variable %q", name)
			}
			if !variable.bound {
				return "${" + variable.globalName + "}", nil
			}
			var output any
			decoder := json.NewDecoder(bytes.NewReader(variable.raw))
			decoder.UseNumber()
			if err := decoder.Decode(&output); err != nil {
				return nil, err
			}
			return output, nil
		}
		// A component binding produces a value, not proto text: it is bound to a
		// child variable and only becomes text when something renders it, which
		// escapes it then. Escaping here as well would escape it twice.
		return renderString(typed, variables, path, renderFinal)
	case []any:
		output := make([]any, 0, len(typed))
		for index, item := range typed {
			if text, ok := item.(string); ok {
				if name, entire := entireVariable(text); entire {
					variable, exists := variables[name]
					if !exists {
						return nil, domainError(CodeSubstitution, path, "unknown variable %q", name)
					}
					if variable.definition.Type == protocol.FormulaVariableStringList && variable.bound {
						var values []string
						if err := json.Unmarshal(variable.raw, &values); err != nil {
							return nil, err
						}
						for _, listValue := range values {
							output = append(output, listValue)
						}
						continue
					}
				}
				rendered, err := renderString(text, variables, fmt.Sprintf("%s[%d]", path, index), renderFinal)
				if err != nil {
					return nil, err
				}
				output = append(output, rendered)
				continue
			}
			output = append(output, item)
		}
		return output, nil
	default:
		return value, nil
	}
}
