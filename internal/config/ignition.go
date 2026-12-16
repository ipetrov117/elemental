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

package config

import (
	"bytes"
	"context"
	"crypto/sha512"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"

	base "github.com/coreos/butane/base/v0_6"

	"github.com/suse/elemental/v3/internal/butane"
	"github.com/suse/elemental/v3/internal/cpio"
	"github.com/suse/elemental/v3/internal/image"
	"github.com/suse/elemental/v3/internal/image/kubernetes"
	"github.com/suse/elemental/v3/internal/template"
	"github.com/suse/elemental/v3/pkg/extensions"
	"github.com/suse/elemental/v3/pkg/manifest/api"
	"github.com/suse/elemental/v3/pkg/manifest/resolver"
	"github.com/suse/elemental/v3/pkg/semverutil"
	"github.com/suse/elemental/v3/pkg/sys/vfs"
)

const (
	ensureSysextUnitName        = "ensure-sysext.service"
	reloadKernelModulesUnitName = "reload-kernel-modules.service"
	updateLinkerCacheUnitName   = "update-linker-cache.service"
	ignitionFileName            = "10-elemental.ign"
	ignitionFromButaneFileName  = "90-butane.ign"
	validateImageUnitName       = "elemental-validate-image.service"
)

var (
	//go:embed templates/ensure-sysext.service
	ensureSysextUnit string

	//go:embed templates/reload-kernel-modules.service
	reloadKernelModulesUnit string

	//go:embed templates/update-linker-cache.service
	updateLinkerCacheUnit string

	//go:embed templates/elemental-validate-image.service.tpl
	validateImageUnitTpl string
)

// configureSystem writes the Ignition configuration file including:
// * Predefined Butane configuration
// * Kubernetes configuration and deployment files
// * Systemd extensions
// * Kubernetes distribution installation service
//
// it builds a CPIO file containing the Ignition configuration at /usr/lib/ignition/base.d, then the CPIO file
// is used as an initrd extension allowing the user to provide additional user configuration to be merged on top.
// For legacy manifests (pre 3.1 releases) it writes the configuration as the user ignition file as part of the
// ignition volume.
func (m *Manager) configureSystem(ctx context.Context, conf *image.Configuration, output Output, manifest *resolver.ResolvedManifest, ext []api.SystemdExtension) error {
	const (
		butaneVariant = "fcos"
		butaneVersion = "1.6.0"
	)
	var (
		butaneCfg butane.Config
		err       error
	)

	butaneCfg.Variant = butaneVariant
	butaneCfg.Version = butaneVersion

	k8sEnabled := conf.IsKubernetesEnabled()

	if m.mode == ModeEmbedded &&
		len(conf.ButaneConfig) == 0 &&
		!k8sEnabled &&
		len(ext) == 0 {
		m.system.Logger().Info("No ignition configuration required")
		return nil
	}

	var roleSpecific map[string]kubernetesCfg
	if k8sEnabled {
		var shared kubernetesCfg
		if shared, roleSpecific, err = m.configureKubernetes(ctx, conf, manifest, output); err != nil {
			return err
		}
		shared.applyTo(&butaneCfg)

		// The embedded configuration serves every node role
		if m.mode == ModeEmbedded {
			for _, role := range []string{roleInit, roleServer, roleAgent} {
				roleSpecific[role].applyTo(&butaneCfg)
			}
		}
	}

	if len(ext) > 0 {
		data, err := extensions.Serialize(ext)
		if err != nil {
			return fmt.Errorf("serializing extensions: %w", err)
		}

		butaneCfg.AddFileInline(extensions.File, &data, 0o644)

		butaneCfg.AddSystemdUnit(ensureSysextUnitName, ensureSysextUnit, true)
		butaneCfg.AddSystemdUnit(reloadKernelModulesUnitName, reloadKernelModulesUnit, true)
		butaneCfg.AddSystemdUnit(updateLinkerCacheUnitName, updateLinkerCacheUnit, true)
	}

	if m.mode == ModeEmbedded {
		return m.writeEmbeddedIgnition(output, butaneCfg, conf, manifest)
	}

	return m.writeExternalIgnition(output, butaneCfg, roleSpecific, conf, manifest)
}

// writeEmbeddedIgnition writes the Ignition configuration that is embedded in the image.
// On legacy manifests (pre v3.1) embedding ignition configuration as part of the initrd
// is not supported, in that case write the user ignition configuration as part of the
// configuration partition.
func (m *Manager) writeEmbeddedIgnition(output Output, cfg butane.Config, conf *image.Configuration, manifest *resolver.ResolvedManifest) error {
	const initrdBaseVer = "3.1.0"
	var cVer semverutil.Version

	refVer, _ := semverutil.Parse(initrdBaseVer)
	if manifest != nil {
		var err error
		if cVer, err = manifest.GetElementalVersion(); err != nil {
			m.system.Logger().Warn("could not parse manifest version: %s", err.Error())
		}
	}
	if cVer.LessThan(refVer) {
		return m.writeUserIgnitionConfig(output, cfg, conf.ButaneConfig)
	}

	return m.writeBaseIgnitionConfig(output, cfg, conf.ButaneConfig)
}

// writeExternalIgnition writes the configuration as Ignition files outside of the image:
// config.ign if Kubernetes is disabled, otherwise one file for each node and node role.
func (m *Manager) writeExternalIgnition(
	output Output,
	sharedCfg butane.Config,
	roleSpecific map[string]kubernetesCfg,
	conf *image.Configuration,
	manifest *resolver.ResolvedManifest,
) error {
	unit, err := writeImageValidationService(manifest.Digest.String(), conf.IsKubernetesEnabled())
	if err != nil {
		return fmt.Errorf("failed generating image validation unit: %w", err)
	}
	sharedCfg.AddSystemdUnit(validateImageUnitName, unit, true)

	userConfig, err := m.compactUserIgnition(conf.ButaneConfig)
	if err != nil {
		return fmt.Errorf("compacting user configuration: %w", err)
	}

	if userConfig != "" {
		sharedCfg.MergeInlineIgnition(userConfig)
	}

	out := filepath.Join(output.FirstbootConfigDir(), filepath.Dir(image.IgnitionFilePath()))
	if !conf.IsKubernetesEnabled() {
		return m.writeIgnition(out, filepath.Base(image.IgnitionFilePath()), sharedCfg)
	}

	return m.writeKubernetesIgnitionFiles(out, sharedCfg, roleSpecific, conf.Kubernetes.Nodes)
}

// writeKubernetesIgnitionFiles writes an Ignition file for each Kubernetes node and node role to the following directories:
//   - roles/{init,server,agent}.ign if no nodes are defined;
//   - nodes/<host>.ign for each defined node, and roles/{server,agent}.ign for later node additions.
//
// Each file holds the shared configuration alongside the configuration specific to its role.
func (m *Manager) writeKubernetesIgnitionFiles(dir string, sharedCfg butane.Config, roleSpecific map[string]kubernetesCfg, nodes kubernetes.Nodes) error {
	initNode, err := kubernetes.FindInitNode(nodes)
	if err != nil {
		return fmt.Errorf("attempting to find init node: %w", err)
	}

	for _, n := range nodes {
		role := n.Type
		if n.Hostname == initNode.Hostname {
			role = roleInit
		}

		c := sharedCfg
		roleSpecific[role].applyTo(&c)
		// The image already has an /etc/hostname, so it has to be overwritten
		c.Storage.Files = append(c.Storage.Files, base.File{
			Path:      "/etc/hostname",
			Mode:      new(0o644),
			Overwrite: new(true),
			Contents:  base.Resource{Inline: new(n.Hostname)},
		})
		if err = m.writeIgnition(dir, filepath.Join("nodes", n.Hostname+image.IgnitionFileExt), c); err != nil {
			return err
		}
	}

	roleFiles := []string{roleServer, roleAgent}
	if len(nodes) == 0 {
		roleFiles = append([]string{roleInit}, roleFiles...)
	}

	runtimeEnvs := map[string]string{
		roleInit:   "IS_INIT_NODE=true\nNODETYPE=server",
		roleServer: "IS_INIT_NODE=false\nNODETYPE=server",
		roleAgent:  "IS_INIT_NODE=false\nNODETYPE=agent",
	}

	for _, role := range roleFiles {
		c := sharedCfg
		roleSpecific[role].applyTo(&c)
		c.AddFileInline(filepath.Join("/", image.RuntimeEnvPath()), new(runtimeEnvs[role]), 0o644)
		if err = m.writeIgnition(dir, filepath.Join("roles", role+image.IgnitionFileExt), c); err != nil {
			return err
		}
	}

	return nil
}

// writeUserIgnitionConfig writes the generated Ignition configuration including the user provided butane configuration
// as the ignition file stored in the 'ignition' volume.
func (m *Manager) writeUserIgnitionConfig(output Output, config butane.Config, butaneConfig map[string]any) (err error) {
	if len(butaneConfig) > 0 {
		m.system.Logger().Info("Translating butane configuration to Ignition syntax")

		ignitionBytes, err := butane.TranslateBytes(m.system, butaneConfig)
		if err != nil {
			return fmt.Errorf("failed translating butane configuration: %w", err)
		}
		config.MergeInlineIgnition(string(ignitionBytes))
	}

	ignitionFile := filepath.Join(output.FirstbootConfigDir(), image.IgnitionFilePath())
	err = butane.WriteIgnitionFile(m.system, config, ignitionFile)
	if err != nil {
		return fmt.Errorf("writing ignition file %q: %w", ignitionFile, err)
	}

	return nil
}

// writeBaseIgnitionConfig renders the generated Ignition configuration including the user provided butane configuration
// as part of a CPIO file, which can be used to extend the OS initrd and include ignition base configuration the expected
// /usr/lib/ignition/base.d path
func (m *Manager) writeBaseIgnitionConfig(output Output, config butane.Config, butaneConfig map[string]any) (err error) {
	tmpDir, err := vfs.TempDir(m.system.FS(), output.RootPath, "initrd")
	if err != nil {
		return fmt.Errorf("creating temporary directory for ignition initrd extension: %w", err)
	}
	defer func() {
		e := m.system.FS().RemoveAll(tmpDir)
		if err == nil && e != nil {
			err = e
		}
	}()

	ignitionFile := filepath.Join(tmpDir, image.IgnitionBaseConfigPath(), ignitionFileName)
	err = butane.WriteIgnitionFile(m.system, config, ignitionFile)
	if err != nil {
		return fmt.Errorf("writing ignition file %q: %w", ignitionFile, err)
	}

	if len(butaneConfig) > 0 {
		m.system.Logger().Info("Translating butane configuration to Ignition syntax")

		butaneFile := filepath.Join(tmpDir, image.IgnitionBaseConfigPath(), ignitionFromButaneFileName)
		err = butane.WriteIgnitionFile(m.system, butaneConfig, butaneFile)
		if err != nil {
			return fmt.Errorf("writing ignition file %q: %w", butaneFile, err)
		}
	}

	return cpio.CreateCPIO(context.Background(), m.system, tmpDir, output.InitrdExtensionFile())
}

// compactUserIgnition translates the user Butane configuration to compact Ignition JSON,
// or returns "" if there is none.
func (m *Manager) compactUserIgnition(butaneConfig map[string]any) (string, error) {
	if len(butaneConfig) == 0 {
		return "", nil
	}

	data, err := butane.TranslateBytes(m.system, butaneConfig, m.externalTranslateOpts()...)
	if err != nil {
		return "", fmt.Errorf("failed translating butane configuration: %w", err)
	}

	var compact bytes.Buffer
	if err = json.Compact(&compact, data); err != nil {
		return "", err
	}

	return compact.String(), nil
}

// externalTranslateOpts returns the options to translate external Ignition configurations with.
func (m *Manager) externalTranslateOpts() []butane.TranslateOpt {
	if m.noFileCompression {
		return []butane.TranslateOpt{butane.WithoutAutoCompression()}
	}

	return nil
}

// writeIgnition writes the provided configuration as compact Ignition JSON under the specified
// <dir>/<name> and its SHA-512 hash to '<name>.sha512'. Lastly it logs the sizes of the produced
// JSON files so that user can easily compare them against their provider's user-data limits.
func (m *Manager) writeIgnition(dir, name string, c butane.Config) error {
	path := filepath.Join(dir, name)

	data, err := butane.TranslateBytes(m.system, c, m.externalTranslateOpts()...)
	if err != nil {
		return fmt.Errorf("translating to ignition bytes: %w", err)
	}

	var compact bytes.Buffer
	if err = json.Compact(&compact, data); err != nil {
		return fmt.Errorf("compacting ignition data: %w", err)
	}

	if err = vfs.MkdirAll(m.system.FS(), filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating directory: %w", err)
	}

	data = compact.Bytes()
	if err = m.system.FS().WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("writing ignition file %q: %w", path, err)
	}

	sum := sha512.Sum512(data)
	hash := "sha512-" + hex.EncodeToString(sum[:])
	if err = m.system.FS().WriteFile(path+".sha512", []byte(hash+"\n"), 0o600); err != nil {
		return fmt.Errorf("writing ignition hash %q: %w", path, err)
	}

	m.system.Logger().Info("  %-24s %7.1f KiB  %s", name, float64(len(data))/1024, hash)
	return nil
}

// writeImageValidationService renders the systemd service that is responsible for validating the current image
// state against the incoming configuration.
func writeImageValidationService(digest string, k8s bool) (string, error) {
	values := struct {
		IncomingReleaseDigest string
		RunningReleaseDigest  string
		KubernetesEnabled     bool
		InstallScript         string
	}{
		IncomingReleaseDigest: digest,
		RunningReleaseDigest:  filepath.Join("/", image.ReleaseDigestPath()),
		KubernetesEnabled:     k8s,
		InstallScript:         filepath.Join("/", image.KubernetesInstallPath(), k8sInstallSh),
	}

	return template.Parse(validateImageUnitName, validateImageUnitTpl, &values)
}
