package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// The same rule as TestEveryParameterTheBDSurfaceEmitsIsDeclaredByItsMethod
// (internal/taskfabric), asserted against the requests bd actually renders
// rather than against a restatement of its parameter builders.
//
// Every corpus golden that captures a mutation carries the signed request
// verbatim, including the JSON-RPC method and its parameters. That makes the
// goldens an exact record of what the compatibility shell puts on the wire, so
// a parameter no method declares -- the nostrig-8va and nostrig-j1c defect
// class, a flag accepted, signed, acknowledged, and dropped -- is visible here
// without running anything. It also covers the surfaces the structural rule
// cannot render, because their parameters are built inside the command tree
// (bd supersede, bd dep add) or carry a pre-signed operation event (bd
// remember).
//
// The check is one-directional by design: it proves nothing about parameters no
// scenario exercises, which is why the structural rule renders the maximal flag
// set alongside it.
func TestEveryGoldenRequestParameterIsDeclaredByItsMethod(t *testing.T) {
	declarations := make(map[string]map[string]struct{})
	for _, descriptor := range taskfabric.MethodDescriptors() {
		declared := make(map[string]struct{})
		for _, name := range append(append([]string(nil), descriptor.Parameters.Required...), descriptor.Parameters.Optional...) {
			declared[name] = struct{}{}
		}
		for _, name := range append([]string{descriptor.Name}, descriptor.Aliases...) {
			declarations[name] = declared
		}
	}

	root := filepath.Join(corpusRoot(), "golden")
	inspected := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".stdout") {
			return err
		}
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		relative, _ := filepath.Rel(root, path)
		for _, line := range strings.Split(string(content), "\n") {
			method, params, ok := goldenRequestParams(line)
			if !ok {
				continue
			}
			inspected++
			declared, known := declarations[method]
			if !known {
				t.Errorf("%s: golden request names unregistered method %q", relative, method)
				continue
			}
			names := make([]string, 0, len(params))
			for name := range params {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				if _, ok := declared[name]; !ok {
					t.Errorf("%s: request to %s carries %q, which the method does not declare, so the coordinator reads it nowhere",
						relative, method, name)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk goldens: %v", err)
	}
	if inspected == 0 {
		t.Fatal("no golden captured a signed request, so the rule proved nothing")
	}
}

// The converse of the rule above, over the same evidence: a golden request that
// omits a parameter its method requires is a request the coordinator refuses,
// captured as a success because a dry run never has it authorized.
func TestEveryGoldenRequestCarriesTheParametersItsMethodRequires(t *testing.T) {
	requirements := make(map[string][]string)
	for _, descriptor := range taskfabric.MethodDescriptors() {
		for _, name := range append([]string{descriptor.Name}, descriptor.Aliases...) {
			requirements[name] = descriptor.Parameters.Required
		}
	}
	root := filepath.Join(corpusRoot(), "golden")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".stdout") {
			return err
		}
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		relative, _ := filepath.Rel(root, path)
		for _, line := range strings.Split(string(content), "\n") {
			method, params, ok := goldenRequestParams(line)
			if !ok || knownIncompleteRequestSurfaces[method] {
				continue
			}
			for _, name := range requirements[method] {
				if _, present := params[name]; !present {
					t.Errorf("%s: request to %s omits %q, which the method requires", relative, method, name)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk goldens: %v", err)
	}
}

// knownIncompleteRequestSurfaces are methods a bd command addresses without
// sending what they require, exempted here so the rule holds over everything
// else rather than being deleted.
//
// `bd mol pour` builds its request in the command tree and sends neither
// `category`, `mode`, nor `evaluation_time`, and sends its bindings as
// `variables`, which `molecule/pour` does not read. Every pour is therefore
// refused (`category must match the proto category`). It is the same class as
// nostrig-br5 and nostrig-cbm but not the same size: the category has to agree
// with the decoded proto, the mode is a vocabulary decision, and the evaluation
// time is the invocation clock the run is planned against. It is reported
// rather than fixed in passing, and this exemption is the record that it is
// known.
var knownIncompleteRequestSurfaces = map[string]bool{"molecule/pour": true}

// goldenRequestParams extracts the method and parameters of the signed request
// one golden line carries, if it carries one.
func goldenRequestParams(line string) (string, map[string]json.RawMessage, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return "", nil, false
	}
	var envelope struct {
		Data struct {
			Request *struct {
				Content string `json:"content"`
			} `json:"request"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(line), &envelope); err != nil || envelope.Data.Request == nil {
		return "", nil, false
	}
	var request struct {
		Method string                     `json:"method"`
		Params map[string]json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal([]byte(envelope.Data.Request.Content), &request); err != nil {
		return "", nil, false
	}
	if strings.TrimSpace(request.Method) == "" {
		return "", nil, false
	}
	return request.Method, request.Params, true
}
