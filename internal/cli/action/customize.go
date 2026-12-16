/*
Copyright © 2025-2026 SUSE LLC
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

package action

import (
	"cmp"
	"context"
	"fmt"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/urfave/cli/v3"

	cmdpkg "github.com/suse/elemental/v3/internal/cli/cmd"
	"github.com/suse/elemental/v3/internal/config"
	"github.com/suse/elemental/v3/internal/customize"
	"github.com/suse/elemental/v3/internal/image"
	"github.com/suse/elemental/v3/internal/image/install"
	"github.com/suse/elemental/v3/pkg/cache"
	"github.com/suse/elemental/v3/pkg/extractor"
	"github.com/suse/elemental/v3/pkg/sys"
	"github.com/suse/elemental/v3/pkg/sys/platform"
	"github.com/suse/elemental/v3/pkg/sys/vfs"
)

func Customize(ctx context.Context, cmd *cli.Command) error {
	if cmd.Root().Metadata == nil || cmd.Root().Metadata["system"] == nil {
		return fmt.Errorf("error setting up initial configuration")
	}
	system := cmd.Root().Metadata["system"].(*sys.System)
	logger := system.Logger()
	fs := system.FS()
	args := &cmdpkg.CustomizeArgs

	imagePath, configPath := resolveOutputPaths(fs, args)
	targetPath := cmp.Or(imagePath, filepath.Join(configPath, "ignition"))
	if exists, _ := vfs.Exists(fs, targetPath); exists {
		logger.Error("Output path %s already exists, will not overwrite", targetPath)
		return fmt.Errorf("output path %s already exists", targetPath)
	}

	overlayPaths, err := resolveOverlayPaths(fs, imagePath, args.Overlays)
	if err != nil {
		logger.Error("Resolving overlay image paths failed")
		return err
	}

	logger.Info("Customizing %s", targetPath)

	output, err := config.NewOutput(fs, "", configPath)
	if err != nil {
		logger.Error("Creating working directory failed")
		return err
	}

	defer func() {
		logger.Debug("Cleaning up working directory")
		if rmErr := output.Cleanup(fs); rmErr != nil {
			logger.Error("Cleaning up working directory failed: %v", rmErr)
		}
	}()

	def, err := digestCustomizeDefinition(fs, args, imagePath, overlayPaths)
	if err != nil {
		logger.Error("Digesting image definition from customize flags failed")
		return err
	}

	ctxCancel, cancelFunc := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer cancelFunc()

	c, err := setupCache(system, args)
	if err != nil {
		logger.Error("Setting up cache failed")
		return err
	}

	cfgMode := config.ModeEmbedded
	if args.Mode == cmdpkg.ModeExternal {
		cfgMode = config.ModeExternal
		if args.ConfigOnly {
			cfgMode = config.ModeExternalConfigOnly
		}
	}

	manager := config.NewManager(system, config.WithCache(c), config.WithAirgap(args.Airgap), config.WithConfigMode(cfgMode))

	logger.Info("Configuring image components")
	rm, err := manager.ConfigureComponents(ctxCancel, def.Configuration, output)
	if err != nil {
		logger.Error("Configuring image components failed")
		return err
	}

	if args.ConfigOnly {
		return nil
	}

	customizeRunner, err := setupCustomizeRunner(ctxCancel, system, output, c)
	if err != nil {
		logger.Error("Setting up customization runner failed")
		return err
	}

	return customizeRunner.Run(ctxCancel, def, rm, output)
}

func resolveOutputPaths(fs vfs.FS, args *cmdpkg.CustomizeFlags) (imagePath, configPath string) {
	timestamp := time.Now().UTC().Format("2006-01-02T15-04-05")
	if args.ConfigOnly {
		return "", cmp.Or(args.OutputPath, filepath.Join(args.ConfigDir, "config-"+timestamp))
	}

	imagePath = args.OutputPath
	imageName := fmt.Sprintf("image-%s.%s", timestamp, args.MediaType)
	if imagePath == "" {
		imagePath = filepath.Join(args.ConfigDir, imageName)
	} else if isDir, err := vfs.IsDir(fs, imagePath); err == nil && isDir {
		imagePath = filepath.Join(imagePath, imageName)
	}

	if args.Mode == cmdpkg.ModeSplit || args.Mode == cmdpkg.ModeExternal {
		imagePathBase := filepath.Base(imagePath)
		baseName := strings.TrimSuffix(imagePathBase, filepath.Ext(imagePathBase))

		configPath = filepath.Join(filepath.Dir(imagePath), baseName+"-config")
	}

	return imagePath, configPath
}

// resolveOverlayPaths maps the given overlay names to '<name>.qcow2' files placed next to the
// output image. It fails if a name is not a plain file name, is repeated, or the file already exists.
func resolveOverlayPaths(fs vfs.FS, imagePath string, names []string) ([]string, error) {
	// Overlay paths are built with filepath.Join, which cleans them, so compare them against
	// the cleaned image path. Otherwise e.g. './base.qcow2' and 'base.qcow2' would not match.
	imagePath = filepath.Clean(imagePath)

	paths := []string{}
	seen := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || name == "." || name == ".." || strings.ContainsRune(name, filepath.Separator) {
			return nil, fmt.Errorf("invalid overlay name '%s', expected a plain file name", name)
		}
		if !strings.HasSuffix(name, ".qcow2") {
			name += ".qcow2"
		}

		path := filepath.Join(filepath.Dir(imagePath), name)
		if path == imagePath {
			return nil, fmt.Errorf("overlay '%s' cannot have the same path as the output image", name)
		}
		if seen[path] {
			return nil, fmt.Errorf("overlay '%s' is specified more than once", name)
		}
		if exists, _ := vfs.Exists(fs, path); exists {
			return nil, fmt.Errorf("overlay image path %s already exists", path)
		}

		seen[path] = true
		paths = append(paths, path)
	}
	return paths, nil
}

func setupCustomizeRunner(ctx context.Context, s *sys.System, output config.Output, c *cache.Cache) (*customize.Runner, error) {
	extr, err := setupFileExtractor(ctx, s, output, c)
	if err != nil {
		return nil, fmt.Errorf("setting up file extractor: %w", err)
	}

	return &customize.Runner{
		System:        s,
		FileExtractor: extr,
	}, nil
}

func setupCache(s *sys.System, args *cmdpkg.CustomizeFlags) (*cache.Cache, error) {
	policy := cache.Policy{Mode: cache.Mode(args.Cache)}

	cacheDir, err := resolveCacheDir(s, args.CacheDir, args.ConfigDir, policy)
	if err != nil {
		return nil, err
	}

	return cache.New(cacheDir,
		cache.WithFS(s.FS()),
		cache.WithLogger(s.Logger()),
		cache.WithPolicy(policy),
	)
}

func resolveCacheDir(s *sys.System, cacheDir, configDir string, policy cache.Policy) (string, error) {
	if policy.Mode == cache.Off {
		return cacheDir, nil
	}

	exists, err := vfs.Exists(s.FS(), cacheDir)
	if err != nil {
		return "", fmt.Errorf("checking cache directory '%s': %w", cacheDir, err)
	}
	if exists {
		return cacheDir, nil
	}

	if cacheDir == cache.DefaultDir {
		fallback := filepath.Join(configDir, "cache")
		s.Logger().Info("No cache directory mounted at %s, using %s", cache.DefaultDir, fallback)
		return fallback, nil
	}

	return "", fmt.Errorf("cache directory '%s' does not exist, make sure it is mounted", cacheDir)
}

func setupFileExtractor(ctx context.Context, s *sys.System, outDir config.Output, c *cache.Cache) (extr *extractor.OCIFileExtractor, err error) {
	const isoSearchGlob = "/iso/*.iso"

	if err := vfs.MkdirAll(s.FS(), outDir.ISOStoreDir(), vfs.DirPerm); err != nil {
		return nil, fmt.Errorf("creating ISO store directory: %w", err)
	}

	return extractor.New(
		s,
		[]string{isoSearchGlob},
		extractor.WithStore(outDir.ISOStoreDir()),
		extractor.WithContext(ctx),
		extractor.WithCache(c),
	)
}

func digestCustomizeDefinition(f vfs.FS, args *cmdpkg.CustomizeFlags, imagePath string, overlays []string) (*image.Definition, error) {
	p, err := platform.Parse(args.Platform)
	if err != nil {
		return nil, fmt.Errorf("error parsing platform %s", args.Platform)
	}

	conf, err := config.Parse(f, args.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("parsing configuration directory %s: %w", args.ConfigDir, err)
	}

	if !args.ConfigOnly && conf.Installation == (install.Installation{}) {
		return nil, fmt.Errorf("install.yaml is required for image customization")
	}

	return &image.Definition{
		Image: image.Image{
			ImageType:       args.MediaType,
			Platform:        p,
			OutputImageName: imagePath,
			Overlays:        overlays,
		},
		Configuration: conf,
	}, nil
}
