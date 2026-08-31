package formula

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type ArtifactStore interface {
	Put(proto ProtoV1) (string, error)
	Get(protoDigest string) (ProtoV1, error)
}

type FileArtifactStore struct {
	Root string
}

func (store FileArtifactStore) Put(proto ProtoV1) (string, error) {
	if err := ValidateProto(proto); err != nil {
		return "", err
	}
	if !digestName(proto.ProtoDigest) {
		return "", domainError(CodeProtoDigest, "proto_digest", "invalid digest")
	}
	root, err := filepath.Abs(store.Root)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", fmt.Errorf("create proto store: %w", err)
	}
	path := filepath.Join(root, proto.ProtoDigest+".json")
	if existing, err := store.Get(proto.ProtoDigest); err == nil {
		if existing.ProtoDigest != proto.ProtoDigest {
			return "", domainError(CodeProtoDigest, path, "existing artifact conflicts with digest")
		}
		return path, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := WriteProtoAtomic(path, proto); err != nil {
		return "", err
	}
	return path, nil
}

func (store FileArtifactStore) Get(protoDigest string) (ProtoV1, error) {
	if !digestName(protoDigest) {
		return ProtoV1{}, domainError(CodeProtoDigest, "proto_digest", "invalid digest")
	}
	root, err := filepath.Abs(store.Root)
	if err != nil {
		return ProtoV1{}, err
	}
	path := filepath.Join(root, protoDigest+".json")
	body, err := os.ReadFile(path)
	if err != nil {
		return ProtoV1{}, err
	}
	proto, err := DecodeProto(body)
	if err != nil {
		return ProtoV1{}, fmt.Errorf("read proto artifact %s: %w", path, err)
	}
	if proto.ProtoDigest != protoDigest {
		return ProtoV1{}, domainError(CodeProtoDigest, path, "artifact filename and digest disagree")
	}
	return proto, nil
}

func DecodeProto(body []byte) (ProtoV1, error) {
	if len(body) == 0 || len(body) > MaxProtoBytes {
		return ProtoV1{}, domainError(CodeLimitExceeded, "proto", "proto must be 1..%d bytes", MaxProtoBytes)
	}
	if err := inspectJSON(body); err != nil {
		return ProtoV1{}, wrapError(CodeDecode, "proto", "decode proto", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var proto ProtoV1
	if err := decoder.Decode(&proto); err != nil {
		return ProtoV1{}, wrapError(CodeDecode, "proto", "decode proto", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return ProtoV1{}, domainError(CodeDecode, "proto", "proto contains trailing values")
	}
	if err := ValidateProto(proto); err != nil {
		return ProtoV1{}, err
	}
	return proto, nil
}

func WriteProtoAtomic(path string, proto ProtoV1) error {
	if err := ValidateProto(proto); err != nil {
		return err
	}
	body, err := json.MarshalIndent(proto, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if len(body) > MaxProtoBytes {
		return domainError(CodeLimitExceeded, path, "proto exceeds %d bytes", MaxProtoBytes)
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(directory, ".proto-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	cleanup := func() {
		_ = temporary.Close()
		_ = os.Remove(temporaryPath)
	}
	if err := temporary.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := temporary.Write(body); err != nil {
		cleanup()
		return err
	}
	if err := temporary.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	return nil
}

func digestName(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}
