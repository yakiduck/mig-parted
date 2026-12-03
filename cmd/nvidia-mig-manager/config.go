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
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
	log "github.com/sirupsen/logrus"
	"sigs.k8s.io/yaml"

	migv1 "github.com/NVIDIA/mig-parted/api/spec/v1"
)

// waitForMigConfig handles node label updates arriving before kubelet has
// projected the corresponding ConfigMap update into the pod's volume.
func waitForMigConfig(ctx context.Context, configFile, migConfig string, timeout time.Duration) error {
	if configFile == "-" {
		return nil
	}
	if err := validateConfigFile(configFile, migConfig); err == nil {
		return nil
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create config watcher: %w", err)
	}
	defer watcher.Close()

	// ConfigMap projections replace the ..data symlink atomically. Watching
	// the file itself would keep watching the old inode after the first update.
	if err := watcher.Add(filepath.Dir(configFile)); err != nil {
		return fmt.Errorf("watch config directory: %w", err)
	}

	// Recheck after registering the watch so updates during setup are not lost.
	lastErr := validateConfigFile(configFile, migConfig)
	if lastErr == nil {
		return nil
	}
	log.Infof("Waiting for MIG config %q in %s", migConfig, configFile)

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for MIG config %q: %w (last validation error: %v)", migConfig, ctx.Err(), lastErr)
		case _, ok := <-watcher.Events:
			if !ok {
				return fmt.Errorf("config watcher closed")
			}
			lastErr = validateConfigFile(configFile, migConfig)
			if lastErr == nil {
				log.Info("MIG config is updated")
				return nil
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return fmt.Errorf("config watcher closed")
			}
			return fmt.Errorf("watch config directory: %w", err)
		}
	}
}

func validateConfigFile(configFile, migConfig string) error {
	configYAML, err := os.ReadFile(configFile)
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	var spec migv1.Spec
	if err := yaml.Unmarshal(configYAML, &spec); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}
	if _, ok := spec.MigConfigs[migConfig]; !ok {
		return fmt.Errorf("the requested MIG configuration %q is not present in the configuration file", migConfig)
	}
	return nil
}
