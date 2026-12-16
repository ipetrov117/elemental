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
	"encoding/hex"
	"encoding/json"
	iofs "io/fs"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/coreos/ignition/v2/config/v3_5/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/suse/elemental/v3/internal/butane"
	v0 "github.com/suse/elemental/v3/internal/config/v0"
	"github.com/suse/elemental/v3/internal/image"
	"github.com/suse/elemental/v3/internal/image/kubernetes"
	"github.com/suse/elemental/v3/internal/image/release"
	"github.com/suse/elemental/v3/pkg/log"
	"github.com/suse/elemental/v3/pkg/manifest/api"
	"github.com/suse/elemental/v3/pkg/manifest/api/core"
	"github.com/suse/elemental/v3/pkg/manifest/resolver"
	"github.com/suse/elemental/v3/pkg/sys"
	sysmock "github.com/suse/elemental/v3/pkg/sys/mock"
	"github.com/suse/elemental/v3/pkg/sys/vfs"
)

var _ = Describe("Ignition configuration", func() {
	var output = Output{
		RootPath: "/_out",
	}

	var system *sys.System
	var fs vfs.FS
	var cleanup func()
	var err error
	var m *Manager
	var buffer *bytes.Buffer
	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
		buffer = &bytes.Buffer{}
		fs, cleanup, err = sysmock.TestFS(map[string]any{
			"/etc/kubernetes/config/server.yaml":     "",
			"/etc/kubernetes/config/registries.yaml": "key: 'value'\n",
		})
		Expect(err).ToNot(HaveOccurred())

		Expect(vfs.MkdirAll(fs, output.RootPath, vfs.DirPerm)).To(Succeed())

		system, err = sys.NewSystem(
			sys.WithLogger(log.New(log.WithBuffer(buffer))),
			sys.WithFS(fs),
		)
		Expect(err).ToNot(HaveOccurred())

		m = NewManager(system,
			WithUnpackFunc(func(ctx context.Context, imageRef, destDir string) error {
				installSh := filepath.Join(destDir, "install.sh")
				return fs.WriteFile(installSh, []byte("#!/bin/sh\necho test"), 0755)
			}),
		)
	})

	AfterEach(func() {
		cleanup()
	})

	It("Does no Ignition configuration if data is not provided", func() {
		conf := &image.Configuration{}

		ignitionFile := filepath.Join(output.FirstbootConfigDir(), image.IgnitionFilePath())

		Expect(m.configureSystem(ctx, conf, output, nil, nil)).To(Succeed())
		ok, err := vfs.Exists(system.FS(), ignitionFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse())
	})

	It("Translates given ButaneConfig to an Ignition file as an embedded merge", func() {
		var butaneConf map[string]any

		butaneConfigString := `
version: 1.6.0
variant: fcos
passwd:
  users:
  - name: pipo
    password_hash: $y$j9T$aUmgEDoFIDPhGxEe2FUjc/$C5A...
`

		Expect(v0.ParseAny([]byte(butaneConfigString), &butaneConf)).To(Succeed())

		conf := &image.Configuration{
			ButaneConfig: butaneConf,
		}

		Expect(err).NotTo(HaveOccurred())

		Expect(m.configureSystem(ctx, conf, output, nil, nil)).To(Succeed())
		ok, err := vfs.Exists(system.FS(), output.InitrdExtensionFile())
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeTrue())
		ignition, err := system.FS().ReadFile(output.InitrdExtensionFile())
		Expect(err).NotTo(HaveOccurred())
		Expect(ignition).To(ContainSubstring(filepath.Join(image.IgnitionBaseConfigPath(), ignitionFromButaneFileName)))
	})

	It("Configures kubernetes via Ignition with the given k8s script", func() {
		// includes registries configuration
		conf := &image.Configuration{
			Release: release.Release{
				Components: release.Components{
					Kubernetes: &struct{}{},
				},
			},
			Kubernetes: kubernetes.Kubernetes{
				Config: kubernetes.Config{
					RegistriesFilePath: "/etc/kubernetes/config/registries.yaml",
				},
			},
		}

		rm := &resolver.ResolvedManifest{
			CorePlatform: &core.ReleaseManifest{
				Components: core.Components{
					Kubernetes: &core.Kubernetes{},
				},
			},
		}

		Expect(m.configureSystem(ctx, conf, output, rm, nil)).To(Succeed())
		ok, err := vfs.Exists(system.FS(), output.InitrdExtensionFile())
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeTrue())
		ignition, err := system.FS().ReadFile(output.InitrdExtensionFile())
		Expect(err).NotTo(HaveOccurred())

		// No butane.yaml, manifests or helm charts only the registries.yaml and k8s
		Expect(ignition).NotTo(ContainSubstring("merge"))
		Expect(ignition).NotTo(ContainSubstring("/etc/elemental/extensions.yaml"))
		Expect(ignition).NotTo(ContainSubstring("Kubernetes Resources Installer"))
		Expect(ignition).To(ContainSubstring("Kubernetes Installation and Configuration"))
		Expect(ignition).To(ContainSubstring("/var/lib/elemental/kubernetes/registries.yaml"))
	})

	It("Writes systemd extension via Ignition", func() {
		conf := &image.Configuration{}
		ext := []api.SystemdExtension{{Name: "ext1", Image: "ext1-image"}}

		Expect(m.configureSystem(ctx, conf, output, nil, ext)).To(Succeed())

		ok, err := vfs.Exists(system.FS(), output.InitrdExtensionFile())
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeTrue())

		ignition, err := system.FS().ReadFile(output.InitrdExtensionFile())
		Expect(err).NotTo(HaveOccurred())

		Expect(ignition).To(ContainSubstring("/etc/elemental/extensions.yaml"))
		Expect(ignition).To(ContainSubstring("Reload systemd units"))
		Expect(ignition).To(ContainSubstring("Reload kernel modules"))
		Expect(ignition).To(ContainSubstring("Update linker cache"))
		Expect(ignition).NotTo(ContainSubstring("merge"))
		Expect(ignition).NotTo(ContainSubstring("Kubernetes Resources Installer"))
		Expect(ignition).NotTo(ContainSubstring("Kubernetes Config Installer"))
		Expect(ignition).NotTo(ContainSubstring("/var/lib/elemental/kubernetes/registries.yaml"))
	})

	It("Fails to translate a butaneConfig with a wrong version or variant", func() {
		var butane map[string]any

		butaneConfigString := `
version: 0.0.1
variant: unknown
passwd:
  users:
  - name: pipo
    ssh_authorized_keys:
    - key1
`
		Expect(v0.ParseAny([]byte(butaneConfigString), &butane)).To(Succeed())
		conf := &image.Configuration{
			ButaneConfig: butane,
		}

		Expect(m.configureSystem(ctx, conf, output, nil, nil)).To(MatchError(
			ContainSubstring("No translator exists for variant unknown with version"),
		))
		ok, err := vfs.Exists(system.FS(), output.InitrdExtensionFile())
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse())
	})

	It("Translate a ButaneConfig with unknown keys by ignoring them and throws warning messages", func() {
		var butane map[string]any

		butaneConfigString := `
version: 1.6.0
variant: fcos
passwd:
  usrs:
  - name: pipo
    password_hash: $y$j9T$aUmgEDoFIDPhGxEe2FUjc/$C5A...
`
		Expect(v0.ParseAny([]byte(butaneConfigString), &butane)).To(Succeed())
		conf := &image.Configuration{
			ButaneConfig: butane,
		}

		Expect(m.configureSystem(ctx, conf, output, nil, nil)).To(Succeed())

		// Igntion files are generated inside the CPIO extension
		cpioContent, err := system.FS().ReadFile(output.InitrdExtensionFile())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(cpioContent)).To(ContainSubstring(ignitionFileName))
		Expect(string(cpioContent)).To(ContainSubstring(ignitionFromButaneFileName))

		Expect(buffer.String()).To(ContainSubstring("translating Butane to Ignition reported non-fatal entries"))
	})

	Context("Elemental version based user ignition", func() {
		var ignitionFile string

		manifestWith := func(version string) *resolver.ResolvedManifest {
			return &resolver.ResolvedManifest{
				CorePlatform: &core.ReleaseManifest{
					Metadata: &core.Metadata{
						Elemental: &core.Elemental{Version: version},
					},
				},
			}
		}

		BeforeEach(func() {
			ignitionFile = filepath.Join(output.FirstbootConfigDir(), image.IgnitionFilePath())
		})

		It("Merges the butane config into the user ignition file if elemental version is older than 3.1.0", func() {
			var butaneConf map[string]any
			Expect(v0.ParseAny([]byte("version: 1.6.0\nvariant: fcos\npasswd:\n  users:\n  - name: pipo\n"), &butaneConf)).To(Succeed())
			conf := &image.Configuration{ButaneConfig: butaneConf}

			Expect(m.configureSystem(ctx, conf, output, manifestWith("3.0.0"), nil)).To(Succeed())

			data, err := fs.ReadFile(ignitionFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("merge"))
		})

		It("Fails if the butane config cannot be translated", func() {
			var butaneConf map[string]any
			Expect(v0.ParseAny([]byte("version: 0.0.1\nvariant: unknown\n"), &butaneConf)).To(Succeed())
			conf := &image.Configuration{ButaneConfig: butaneConf}

			Expect(m.configureSystem(ctx, conf, output, manifestWith("3.0.0"), nil)).To(MatchError(
				ContainSubstring("failed translating butane configuration"),
			))
		})

		DescribeTable("Does not write the user ignition file",
			func(rm *resolver.ResolvedManifest) {
				var butaneConf map[string]any
				Expect(v0.ParseAny([]byte("version: 1.6.0\nvariant: fcos\npasswd:\n  users:\n  - name: pipo\n"), &butaneConf)).To(Succeed())
				conf := &image.Configuration{ButaneConfig: butaneConf}
				Expect(m.configureSystem(ctx, conf, output, rm, nil)).To(Succeed())

				ok, err := vfs.Exists(fs, ignitionFile)
				Expect(err).NotTo(HaveOccurred())
				Expect(ok).To(BeFalse())
			},
			Entry("with elemental version equal to 3.1.0", manifestWith("3.1.0")),
			Entry("with elemental version newer than 3.1.0", manifestWith("3.2.0")),
			Entry("with an unparsable elemental version", manifestWith("not-a-version")),
			Entry("with a nil manifest", nil),
			Entry("with a nil core platform", &resolver.ResolvedManifest{}),
			Entry("without core platform metadata", &resolver.ResolvedManifest{CorePlatform: &core.ReleaseManifest{}}),
			Entry("without elemental metadata", &resolver.ResolvedManifest{
				CorePlatform: &core.ReleaseManifest{Metadata: &core.Metadata{}},
			}),
		)
	})

	Context("External configuration", func() {
		k8s := filepath.Join("/", image.KubernetesPath())
		runtimeEnv := filepath.Join("/", image.RuntimeEnvPath())
		helmFile := filepath.Join(k8s, "helm", "rancher.yaml")
		helmSecret := filepath.Join("/", image.KubernetesManifestsPath(), "rancher-secret.yaml")

		var rm *resolver.ResolvedManifest
		ignitionDir := filepath.Join(output.FirstbootConfigDir(), filepath.Dir(image.IgnitionFilePath()))

		readIgnitionCfg := func(name string) ignitionContent {
			data, err := fs.ReadFile(filepath.Join(ignitionDir, name))
			Expect(err).ToNot(HaveOccurred())
			Expect(data).ToNot(ContainSubstring("\n"))

			var c ignitionContent
			Expect(json.Unmarshal(data, &c)).To(Succeed())
			return c
		}

		writtenIgnitionCfgs := func() (files []string) {
			for _, pattern := range []string{"*.ign", "*/*.ign"} {
				found, err := vfs.FindFiles(fs, ignitionDir, pattern)
				Expect(err).ToNot(HaveOccurred())
				for _, f := range found {
					files = append(files, strings.TrimPrefix(f, ignitionDir+"/"))
				}
			}
			return files
		}

		k8sConf := func(nodes kubernetes.Nodes) *image.Configuration {
			return &image.Configuration{
				Release:    release.Release{Components: release.Components{Kubernetes: &struct{}{}, HelmCharts: []release.HelmChart{{Name: "rancher"}}}},
				Kubernetes: kubernetes.Kubernetes{Nodes: nodes},
			}
		}

		BeforeEach(func() {
			helm := &helmConfiguratorMock{
				configureFunc: func(_ *image.Configuration, _ *resolver.ResolvedManifest, c *butane.Config) ([]string, error) {
					c.AddFileInline(helmFile, new("chart"), 0o600)
					c.AddFileInline(helmSecret, new("secret"), 0o600)
					return []string{"rancher.yaml"}, nil
				},
			}
			m = NewManager(system, WithConfigMode(ModeExternal), WithHelm(helm))

			rm = &resolver.ResolvedManifest{
				CorePlatform: &core.ReleaseManifest{Components: core.Components{Kubernetes: &core.Kubernetes{}}},
				Digest:       "sha256:abc",
			}
		})

		It("writes only config.ign if Kubernetes is disabled", func() {
			conf := &image.Configuration{ButaneConfig: map[string]any{"variant": "fcos", "version": "1.6.0"}}
			Expect(m.configureSystem(ctx, conf, output, rm, nil)).To(Succeed())

			Expect(writtenIgnitionCfgs()).To(ConsistOf("config.ign"))
			c := readIgnitionCfg("config.ign")
			Expect(c.units()).To(ContainElement(validateImageUnitName))
			Expect(c.Ignition.Config.Merge).To(HaveLen(1))

			info, err := fs.Stat(filepath.Join(ignitionDir, "config.ign"))
			Expect(err).ToNot(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(iofs.FileMode(0o600)))
		})

		It("writes the hash of each file next to it and logs its size", func() {
			Expect(m.configureSystem(ctx, k8sConf(nil), output, rm, nil)).To(Succeed())

			for _, name := range []string{"roles/init.ign", "roles/server.ign", "roles/agent.ign"} {
				data, err := fs.ReadFile(filepath.Join(ignitionDir, name))
				Expect(err).ToNot(HaveOccurred())
				sum := sha512.Sum512(data)
				hash := "sha512-" + hex.EncodeToString(sum[:])

				stored, err := fs.ReadFile(filepath.Join(ignitionDir, name+".sha512"))
				Expect(err).ToNot(HaveOccurred())
				Expect(string(stored)).To(Equal(hash + "\n"))
				Expect(buffer.String()).To(MatchRegexp(regexp.QuoteMeta(name) + `\s+\d+\.\d KiB\s+` + hash))
			}
		})

		It("writes one file for each role if no nodes are defined", func() {
			Expect(m.configureSystem(ctx, k8sConf(nil), output, rm, nil)).To(Succeed())
			Expect(writtenIgnitionCfgs()).To(ConsistOf("roles/init.ign", "roles/server.ign", "roles/agent.ign"))

			initIgn, server, agent := readIgnitionCfg("roles/init.ign"), readIgnitionCfg("roles/server.ign"), readIgnitionCfg("roles/agent.ign")
			for _, c := range []ignitionContent{initIgn, server, agent} {
				Expect(c.paths()).To(ContainElements(runtimeEnv, k8s+"/registries.yaml", k8s+"/"+k8sConfDeployScriptName))
				Expect(c.units()).To(ContainElements(k8sConfigUnitName, validateImageUnitName))
				Expect(c.Ignition.Config.Merge).To(BeEmpty())
			}

			Expect(initIgn.paths()).To(ContainElements(k8s+"/init.yaml", helmFile, helmSecret, k8s+"/"+k8sResDeployScriptName))
			Expect(initIgn.paths()).ToNot(ContainElements(k8s+"/server.yaml", k8s+"/agent.yaml"))
			Expect(initIgn.units()).To(ContainElement(k8sResourcesUnitName))

			Expect(server.paths()).To(ContainElement(k8s + "/server.yaml"))
			Expect(agent.paths()).To(ContainElement(k8s + "/agent.yaml"))
			for _, c := range []ignitionContent{server, agent} {
				Expect(c.paths()).ToNot(ContainElements(k8s+"/init.yaml", helmFile, helmSecret))
				Expect(c.units()).ToNot(ContainElement(k8sResourcesUnitName))
			}
			Expect(server.paths()).ToNot(ContainElement(k8s + "/agent.yaml"))
			Expect(agent.paths()).ToNot(ContainElement(k8s + "/server.yaml"))
		})

		It("writes node files for static nodes and role files for more nodes", func() {
			conf := k8sConf(kubernetes.Nodes{
				{Hostname: "cp-1", Type: kubernetes.NodeTypeServer, Init: true},
				{Hostname: "w-1", Type: kubernetes.NodeTypeAgent},
			})
			conf.ButaneConfig = map[string]any{"variant": "fcos", "version": "1.6.0"}
			Expect(m.configureSystem(ctx, conf, output, rm, nil)).To(Succeed())
			Expect(writtenIgnitionCfgs()).To(ConsistOf("nodes/cp-1.ign", "nodes/w-1.ign", "roles/server.ign", "roles/agent.ign"))

			for _, name := range writtenIgnitionCfgs() {
				Expect(readIgnitionCfg(name).Ignition.Config.Merge).To(HaveLen(1))
			}

			cp, w := readIgnitionCfg("nodes/cp-1.ign"), readIgnitionCfg("nodes/w-1.ign")
			for _, c := range []ignitionContent{cp, w} {
				Expect(c.paths()).To(ContainElement("/etc/hostname"))
				Expect(c.paths()).ToNot(ContainElement(runtimeEnv))
			}
			Expect(cp.paths()).To(ContainElements(k8s+"/init.yaml", helmFile))
			Expect(w.paths()).To(ContainElement(k8s + "/agent.yaml"))
		})

		DescribeTable("renders the image validation unit with the build paths",
			func(k8s bool) {
				unit, err := writeImageValidationService("sha512:abc", k8s)
				Expect(err).ToNot(HaveOccurred())
				Expect(unit).To(ContainSubstring("grep -qxF -- sha512:abc " + filepath.Join("/", image.ReleaseDigestPath()) + "; then"))

				k8sCheck := "[ ! -f " + filepath.Join("/", image.KubernetesInstallPath(), k8sInstallSh) + " ]"
				if k8s {
					Expect(unit).To(ContainSubstring(k8sCheck))
				} else {
					Expect(unit).ToNot(ContainSubstring(k8sCheck))
				}
			},
			Entry("with Kubernetes", true),
			Entry("without Kubernetes", false),
		)
	})
})

type ignitionContent struct {
	types.Config
}

func (c ignitionContent) paths() []string {
	var p []string
	for _, f := range c.Storage.Files {
		p = append(p, f.Path)
	}
	return p
}

func (c ignitionContent) units() []string {
	var u []string
	for _, unit := range c.Systemd.Units {
		u = append(u, unit.Name)
	}
	return u
}
