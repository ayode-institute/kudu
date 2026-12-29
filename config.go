// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// defaultConfigPath returns ~/.config/kudu/config.json.
func defaultConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("%w: cannot resolve home directory for kudu config: %v", ErrInvalidRequest, err)
	}
	return filepath.Join(home, ".config", "kudu", "config.json"), nil
}

func validateRecentLimit(limit int) error {
	if limit < MinRecentLimit || limit > MaxRecentLimit {
		return fmt.Errorf("%w: recentLimit must be between %d and %d", ErrInvalidRequest, MinRecentLimit, MaxRecentLimit)
	}
	return nil
}

// resolveRecentLimit selects the recent-transition window: an explicit
// Options.RecentLimit wins, then ~/.config/kudu/config.json (or
// Options.ConfigPath when set), then DefaultRecentLimit.
func resolveRecentLimit(opts Options) (int, error) {
	if opts.RecentLimit != 0 {
		if err := validateRecentLimit(opts.RecentLimit); err != nil {
			return 0, err
		}
	}
	path := strings.TrimSpace(opts.ConfigPath)
	if path == "" {
		var err error
		path, err = defaultConfigPath()
		if err != nil {
			return 0, err
		}
	}
	configured := DefaultRecentLimit
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return 0, fmt.Errorf("%w: read config %s: %v", ErrInvalidRequest, path, err)
		}
	} else {
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 {
			return 0, fmt.Errorf("%w: config %s is empty", ErrInvalidRequest, path)
		}
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.DisallowUnknownFields()
		var config struct {
			RecentLimit *int `json:"recentLimit"`
		}
		if err := decoder.Decode(&config); err != nil {
			return 0, fmt.Errorf("%w: parse config %s: %v", ErrInvalidRequest, path, err)
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			return 0, fmt.Errorf("%w: parse config %s: trailing content", ErrInvalidRequest, path)
		}
		if config.RecentLimit != nil {
			if err := validateRecentLimit(*config.RecentLimit); err != nil {
				return 0, fmt.Errorf("%w: config %s: %v", ErrInvalidRequest, path, err)
			}
			configured = *config.RecentLimit
		}
	}
	if opts.RecentLimit != 0 {
		return opts.RecentLimit, nil
	}
	return configured, nil
}
