/*
Copyright © 2026 SUSE LLC
SPDX-License-Identifier: Apache-2.0

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/
package external

import (
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"path/filepath"
	"strings"

	"github.com/suse/elemental/v3/internal/config"
	"github.com/suse/elemental/v3/internal/image"
	"github.com/suse/elemental/v3/pkg/cache"
	"github.com/suse/elemental/v3/pkg/sys"
	"github.com/suse/elemental/v3/pkg/sys/vfs"
)

// Ignition holds the Ignition JSON configurations generated for the external configuration.
type Ignition struct {
	// OSConfig holds Ignition configuration for a Linux-only environment.
	OSConfig []byte
	// StaticNodeConfigs holds Ignition configurations of each statically defined
	// Kubernetes node under kubernetes/cluster.yaml
	StaticNodeConfigs map[string][]byte
	// NodeRoleConfigs holds generic Ignition configuration for each Kubernetes node role type (e.g. "init", "server", "agent").
	// When used in combination with statically defined Kubernetes nodes, holds only "server" and "agent" roles.
	NodeRoleConfigs map[string][]byte
}

type Opt func(*options)

type options struct {
	system            *sys.System
	cache             *cache.Cache
	noFileCompression bool
}

func newOptions(opts ...Opt) (options, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	if o.system == nil {
		s, err := sys.NewSystem()
		if err != nil {
			return o, fmt.Errorf("initializing system: %w", err)
		}
		o.system = s
	}

	if o.cache == nil {
		o.cache = cache.Disabled(o.system.FS())
	}

	return o, nil
}

func WithSystem(s *sys.System) Opt {
	return func(o *options) {
		o.system = s
	}
}

func WithCache(c *cache.Cache) Opt {
	return func(o *options) {
		o.cache = c
	}
}

// WithoutFileCompression writes the file contents uncompressed, for consumers that compress
// each Ignition configuration as a whole (e.g. into cloud user data).
func WithoutFileCompression() Opt {
	return func(o *options) {
		o.noFileCompression = true
	}
}

// GenerateIgnition generates an ignition config based on the provided configuration directory.
func GenerateIgnition(ctx context.Context, configDir string, opts ...Opt) (*Ignition, error) {
	o, err := newOptions(opts...)
	if err != nil {
		return nil, fmt.Errorf("initializing options: %w", err)
	}
	s := o.system

	conf, err := config.Parse(s.FS(), configDir)
	if err != nil {
		return nil, fmt.Errorf("parsing configuration directory %s: %w", configDir, err)
	}

	output, err := config.NewOutput(s.FS(), "", "")
	if err != nil {
		return nil, fmt.Errorf("creating working directory: %w", err)
	}
	defer func() { _ = output.Cleanup(s.FS()) }()

	managerOpts := []config.Opts{config.WithCache(o.cache), config.WithConfigMode(config.ModeExternalConfigOnly)}
	if o.noFileCompression {
		managerOpts = append(managerOpts, config.WithoutFileCompression())
	}

	m := config.NewManager(s, managerOpts...)
	if _, err = m.ConfigureComponents(ctx, conf, output); err != nil {
		return nil, fmt.Errorf("generating external configuration: %w", err)
	}

	return generateIgnition(s.FS(), filepath.Join(output.FirstbootConfigDir(), "ignition"))
}

// generateIgnition generates an Ignition struct from the specified directory.
func generateIgnition(fs vfs.FS, dir string) (*Ignition, error) {
	root, err := readIgnitionDir(fs, dir)
	if err != nil {
		return nil, err
	}

	nodes, err := readIgnitionDir(fs, filepath.Join(dir, "nodes"))
	if err != nil {
		return nil, err
	}

	roles, err := readIgnitionDir(fs, filepath.Join(dir, "roles"))
	if err != nil {
		return nil, err
	}

	if len(root) == 0 && len(nodes) == 0 && len(roles) == 0 {
		return nil, fmt.Errorf("no ignition generated under %s", dir)
	}

	osConfig := strings.TrimSuffix(filepath.Base(image.IgnitionFilePath()), image.IgnitionFileExt)
	return &Ignition{OSConfig: root[osConfig], StaticNodeConfigs: nodes, NodeRoleConfigs: roles}, nil
}

// readIgnitionDir returns a map for the Ignition configurations found inside the specified directory.
// Configurations are keyed by file name with a stripped extension. An empty/missing directory produces
// an empty map.
func readIgnitionDir(fs vfs.FS, dir string) (map[string][]byte, error) {
	entries, err := fs.ReadDir(dir)
	if err != nil && !errors.Is(err, iofs.ErrNotExist) {
		return nil, fmt.Errorf("reading generated ignition: %w", err)
	}

	files := map[string][]byte{}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), image.IgnitionFileExt)
		if !ok || !e.Type().IsRegular() {
			continue
		}

		if files[name], err = fs.ReadFile(filepath.Join(dir, e.Name())); err != nil {
			return nil, fmt.Errorf("reading generated ignition: %w", err)
		}
	}

	return files, nil
}
