// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

//go:build linux

package kudu

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// fuseSuperMagic identifies a FUSE filesystem in statfs.
const fuseSuperMagic = 0x65735546

type sassabyBackend struct {
	root string
}

func newSassabyBackend(root string) (Backend, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrNotMounted, abs)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(abs, &st); err != nil {
		return nil, err
	}
	if uint32(st.Type) != fuseSuperMagic {
		return nil, fmt.Errorf("%w: %s is not a FUSE mount", ErrNotMounted, abs)
	}
	return &sassabyBackend{root: abs}, nil
}

func (s *sassabyBackend) resolve(virtual string) (string, error) {
	if virtual == "" || strings.HasPrefix(virtual, "/") {
		return "", fmt.Errorf("%w: invalid virtual path %q", ErrInvalidRequest, virtual)
	}
	for _, part := range strings.Split(virtual, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("%w: invalid virtual path %q", ErrInvalidRequest, virtual)
		}
	}
	return filepath.Join(s.root, filepath.FromSlash(virtual)), nil
}

func (s *sassabyBackend) ReadTable(path string) ([]byte, string, error) {
	full, err := s.resolve(path)
	if err != nil {
		return nil, "", err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, "", ErrNotFound
		}
		return nil, "", err
	}
	data, version := stripTrailer(b)
	return data, version, nil
}

func (s *sassabyBackend) CAS(path, expected string, data []byte) (string, error) {
	full, err := s.resolve(path)
	if err != nil {
		return "", err
	}
	target := full + "=" + expected
	flags := os.O_WRONLY | os.O_TRUNC
	if expected == "" {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(target, flags, 0666)
	if err != nil {
		if errors.Is(err, syscall.ESTALE) {
			return "", ErrStale
		}
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrStale
		}
		return "", err
	}
	if err := writeAndSync(f, data); err != nil {
		if errors.Is(err, syscall.ESTALE) {
			return "", ErrStale
		}
		return "", err
	}
	_, version, err := s.ReadTable(path)
	if err != nil {
		return "", err
	}
	if version == "" {
		return "", fmt.Errorf("%w: %s has no content version", ErrCorruptState, path)
	}
	return version, nil
}

func (s *sassabyBackend) Create(path string, data []byte) (string, error) {
	full, err := s.resolve(path)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0666)
	if err != nil {
		return "", err
	}
	if err := writeAndSync(f, data); err != nil {
		return "", err
	}
	_, version, err := s.ReadTable(path)
	if err != nil {
		return "", err
	}
	if version == "" {
		return "", fmt.Errorf("%w: %s has no content version", ErrCorruptState, path)
	}
	return version, nil
}

// AppendRow uses the store's append helper, which resolves the next record
// index at commit. The helper is selected by its name; it is not opened with
// O_APPEND.
func (s *sassabyBackend) AppendRow(path string, row []byte) error {
	full, err := s.resolve(path)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(full+"[_count]", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0666)
	if err != nil {
		return err
	}
	line := append(append([]byte(nil), row...), '\n')
	return writeAndSync(f, line)
}

func (s *sassabyBackend) List(dir string) ([]string, error) {
	full, err := s.resolve(dir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names, nil
}

func (s *sassabyBackend) Remove(path string) error {
	full, err := s.resolve(path)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

func (s *sassabyBackend) Mkdir(path string) error {
	full, err := s.resolve(path)
	if err != nil {
		return err
	}
	return os.Mkdir(full, 0700)
}

func writeAndSync(f *os.File, data []byte) error {
	if len(data) == 0 || data[len(data)-1] != '\n' {
		data = append(append([]byte(nil), data...), '\n')
	}
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// stripTrailer removes the final metadata record, when present, and returns
// the table's content version.
func stripTrailer(b []byte) ([]byte, string) {
	trimmed := bytes.TrimRight(b, "\n")
	if len(trimmed) == 0 {
		return nil, ""
	}
	index := bytes.LastIndexByte(trimmed, '\n')
	last := trimmed[index+1:]
	var meta struct {
		Metadata struct {
			FileVersion string `json:"fileVersion"`
		} `json:"_metadata"`
	}
	if json.Unmarshal(last, &meta) != nil || meta.Metadata.FileVersion == "" {
		return b, ""
	}
	if index < 0 {
		return nil, meta.Metadata.FileVersion
	}
	return trimmed[:index+1], meta.Metadata.FileVersion
}
