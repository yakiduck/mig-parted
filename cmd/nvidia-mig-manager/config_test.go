/*
 * Copyright (c) 2026, NVIDIA CORPORATION. All rights reserved.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testMigConfig(name string) []byte {
	return []byte("version: v1\nmig-configs:\n  " + name + ":\n  - devices: all\n    mig-enabled: false\n")
}

func TestValidateConfigFile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content []byte
		wantErr string
	}{
		{"present", testMigConfig("selected"), ""},
		{"missing config", testMigConfig("other"), "not present"},
		{"invalid YAML", []byte("version: ["), "parse config"},
		{"invalid version", []byte("version: v2"), "unknown version"},
		{"missing file", nil, "read config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.yaml")
			if tc.content != nil {
				require.NoError(t, os.WriteFile(file, tc.content, 0600))
			}
			err := validateConfigFile(file, "selected")
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
		})
	}
}

func TestWaitForMigConfigReady(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(file, testMigConfig("selected"), 0600))
	require.NoError(t, waitForMigConfig(t.Context(), file, "selected", 0))
	require.NoError(t, waitForMigConfig(t.Context(), "-", "selected", 0))
}

func TestWaitForMigConfigUpdates(t *testing.T) {
	for _, projected := range []bool{false, true} {
		name := "regular file"
		if projected {
			name = "ConfigMap symlink"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "config.yaml")
			if projected {
				for _, version := range []string{"..old", "..new"} {
					require.NoError(t, os.Mkdir(filepath.Join(dir, version), 0700))
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, "..old/config.yaml"), testMigConfig("other"), 0600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "..new/config.yaml"), testMigConfig("selected"), 0600))
				require.NoError(t, os.Symlink("..old", filepath.Join(dir, "..data")))
				require.NoError(t, os.Symlink("..data/config.yaml", file))
			} else {
				require.NoError(t, os.WriteFile(file, testMigConfig("other"), 0600))
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- waitForMigConfig(ctx, file, "selected", 5*time.Second) }()
			// Ensure a missing selection keeps waiting before publishing it.
			select {
			case err := <-done:
				t.Fatalf("returned before config update: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			if projected {
				require.NoError(t, os.Symlink("..new", filepath.Join(dir, "..data_tmp")))
				require.NoError(t, os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data")))
			} else {
				require.NoError(t, os.WriteFile(file, testMigConfig("selected"), 0600))
			}
			require.NoError(t, <-done)
		})
	}
}

func TestWaitForMigConfigTimeoutAndCancellation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(file, testMigConfig("other"), 0600))
	err := waitForMigConfig(t.Context(), file, "selected", 10*time.Millisecond)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "not present")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = waitForMigConfig(ctx, file, "selected", time.Minute)
	require.ErrorIs(t, err, context.Canceled)
}
