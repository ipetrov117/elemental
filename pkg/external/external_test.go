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
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"testing"

	"github.com/coreos/ignition/v2/config/v3_5/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/opencontainers/go-digest"
	"github.com/vincent-petithory/dataurl"

	"github.com/suse/elemental/v3/pkg/cache"
	"github.com/suse/elemental/v3/pkg/log"
	"github.com/suse/elemental/v3/pkg/sys"
	sysmock "github.com/suse/elemental/v3/pkg/sys/mock"
	"github.com/suse/elemental/v3/pkg/sys/vfs"
)

const (
	validateImageUnit = "elemental-validate-image.service"
	runtimeEnvPath    = "/var/lib/elemental/runtime.env"

	releaseManifest = `schema: v1
metadata:
  name: suse-core
  creationDate: "2000-01-01"
  elemental:
    version: "3.0"
    image: registry.example.com/elemental:3.0
components:
  operatingSystem:
    image:
      base: registry.example.com/os-base:6.2
      iso: registry.example.com/installer-iso:6.2
  kubernetes:
    version: v1.35.0+rke2r1
    image: registry.example.com/rke2:1.35
  helm:
    charts:
      - name: Elemental Lifecycle Manager
        chart: elemental-lifecycle-manager
        version: 0.1.0
        namespace: elemental-system
        repository: charts
    repositories:
      - name: charts
        url: https://charts.example.com
`

	butaneYAML = `version: 1.6.0
variant: fcos
storage:
  files:
    - path: /etc/foo
      contents:
        inline: hello
`

	clusterYAML = `nodes:
  - hostname: node1.example
    type: server
    init: true
  - hostname: node2.example
    type: agent
`

	releaseYAML = `manifestURI: file://./release-manifest.yaml
components:
  kubernetes: {}
  helm:
    - chart: elemental-lifecycle-manager
`
)

func TestExternalSuite(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "External configuration test suite")
}

var _ = Describe("Generate", Label("external"), func() {
	var fs vfs.FS
	var cleanup func()
	var s *sys.System
	var buffer *bytes.Buffer

	manifestDigest := digest.SHA512.FromString(releaseManifest).String()

	generate := func(configDir string, opts ...Opt) *Ignition {
		ign, err := GenerateIgnition(context.Background(), configDir, append([]Opt{WithSystem(s)}, opts...)...)
		Expect(err).NotTo(HaveOccurred())
		return ign
	}

	BeforeEach(func() {
		var err error
		fs, cleanup, err = sysmock.TestFS(map[string]any{
			"/linux/release.yaml":              "manifestURI: file://./release-manifest.yaml\n",
			"/linux/release-manifest.yaml":     releaseManifest,
			"/linux/butane.yaml":               butaneYAML,
			"/cluster/release.yaml":            releaseYAML,
			"/cluster/release-manifest.yaml":   releaseManifest,
			"/cluster/kubernetes/cluster.yaml": clusterYAML,
			"/roles/release.yaml":              releaseYAML,
			"/roles/release-manifest.yaml":     releaseManifest,
			"/unresolved/release.yaml":         "manifestURI: file://./missing.yaml\n",
		})
		Expect(err).NotTo(HaveOccurred())

		buffer = &bytes.Buffer{}
		s, err = sys.NewSystem(sys.WithFS(fs), sys.WithLogger(log.New(log.WithBuffer(buffer))))
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		cleanup()
	})

	It("generates a single Ignition file without Kubernetes", func() {
		ign := generate("/linux")

		Expect(ign.OSConfig).NotTo(BeEmpty())
		Expect(ign.StaticNodeConfigs).To(BeEmpty())
		Expect(ign.NodeRoleConfigs).To(BeEmpty())

		files := ignitionFiles(ign.OSConfig)
		Expect(files).To(HaveKeyWithValue("/etc/foo", "hello"))
		check := ignitionUnits(ign.OSConfig)[validateImageUnit]
		Expect(check).To(ContainSubstring("grep -qxF -- " + manifestDigest + " "))
		Expect(check).NotTo(ContainSubstring("[ ! -f "))
	})

	It("generates an Ignition file per defined node and per role for additional nodes", func() {
		ign := generate("/cluster")

		Expect(ign.OSConfig).To(BeEmpty())
		Expect(slices.Sorted(maps.Keys(ign.StaticNodeConfigs))).To(Equal([]string{"node1.example", "node2.example"}))
		Expect(slices.Sorted(maps.Keys(ign.NodeRoleConfigs))).To(Equal([]string{"agent", "server"}))

		node1 := ignitionFiles(ign.StaticNodeConfigs["node1.example"])
		Expect(node1).To(HaveKeyWithValue("/etc/hostname", "node1.example"))
		Expect(ignitionUnits(ign.StaticNodeConfigs["node1.example"])[validateImageUnit]).To(And(
			ContainSubstring("grep -qxF -- "+manifestDigest+" "),
			ContainSubstring("[ ! -f "),
		))

		node2 := ignitionFiles(ign.StaticNodeConfigs["node2.example"])
		Expect(node2).To(HaveKeyWithValue("/etc/hostname", "node2.example"))

		agent := ignitionFiles(ign.NodeRoleConfigs["agent"])
		Expect(agent).NotTo(HaveKey("/etc/hostname"))
		Expect(agent).To(HaveKeyWithValue(runtimeEnvPath, "IS_INIT_NODE=false\nNODETYPE=agent"))
		Expect(ignitionUnits(ign.NodeRoleConfigs["agent"])[validateImageUnit]).To(ContainSubstring("grep -qxF -- " + manifestDigest + " "))

		Expect(ignitionFiles(ign.NodeRoleConfigs["server"])).To(HaveKeyWithValue(runtimeEnvPath, "IS_INIT_NODE=false\nNODETYPE=server"))
	})

	It("generates an Ignition file per role, including init, when no nodes are defined", func() {
		ign := generate("/roles")

		Expect(ign.OSConfig).To(BeEmpty())
		Expect(ign.StaticNodeConfigs).To(BeEmpty())
		Expect(slices.Sorted(maps.Keys(ign.NodeRoleConfigs))).To(Equal([]string{"agent", "init", "server"}))
		Expect(ignitionFiles(ign.NodeRoleConfigs["init"])).To(HaveKeyWithValue(runtimeEnvPath, "IS_INIT_NODE=true\nNODETYPE=server"))
	})

	It("generates the same configuration with a cache", func() {
		c, err := cache.New("/cache", cache.WithFS(fs), cache.WithLogger(s.Logger()))
		Expect(err).NotTo(HaveOccurred())

		Expect(generate("/linux", WithCache(c))).To(Equal(generate("/linux")))
	})

	It("logs with the logger of the given system", func() {
		Expect(generate("/linux").OSConfig).NotTo(BeEmpty())
		Expect(buffer.String()).To(ContainSubstring("config.ign"))
	})

	It("fails on an invalid configuration directory", func() {
		_, err := GenerateIgnition(context.Background(), "/missing", WithSystem(s))
		Expect(err).To(MatchError(ContainSubstring("parsing configuration directory")))
	})

	It("fails when the release manifest cannot be resolved", func() {
		_, err := GenerateIgnition(context.Background(), "/unresolved", WithSystem(s))
		Expect(err).To(MatchError(ContainSubstring("generating external configuration")))
	})
})

var _ = Describe("Ignition", Label("external"), func() {
	var fs vfs.FS
	var cleanup func()

	BeforeEach(func() {
		var err error
		fs, cleanup, err = sysmock.TestFS(map[string]any{
			"/ign/config.ign":        `{"config":true}`,
			"/ign/nodes/node1.ign":   `{"node":"node1"}`,
			"/ign/roles/server.ign":  `{"role":"server"}`,
			"/ign/roles/agent.ign.x": "not ignition",
		})
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		cleanup()
	})

	It("reads the Ignition files by name, skipping other files", func() {
		ign, err := generateIgnition(fs, "/ign")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(ign.OSConfig)).To(Equal(`{"config":true}`))
		Expect(ign.StaticNodeConfigs).To(Equal(map[string][]byte{"node1": []byte(`{"node":"node1"}`)}))
		Expect(ign.NodeRoleConfigs).To(Equal(map[string][]byte{"server": []byte(`{"role":"server"}`)}))
	})

	It("fails when no ignition was generated", func() {
		_, err := generateIgnition(fs, "/missing")
		Expect(err).To(MatchError(ContainSubstring("no ignition generated under /missing")))
	})
})

// ignitionFiles returns the decoded contents of the files in an Ignition config by path,
// following inline 'ignition.config.merge' configs as Ignition does on boot.
func ignitionFiles(data []byte) map[string]string {
	Expect(data).NotTo(BeEmpty())

	var cfg types.Config
	Expect(json.Unmarshal(data, &cfg)).To(Succeed())

	files := map[string]string{}
	for _, f := range cfg.Storage.Files {
		files[f.Path] = string(decodeDataURL(f.Contents.Source, f.Contents.Compression))
	}

	for _, m := range cfg.Ignition.Config.Merge {
		maps.Copy(files, ignitionFiles(decodeDataURL(m.Source, m.Compression)))
	}

	return files
}

func ignitionUnits(data []byte) map[string]string {
	Expect(data).NotTo(BeEmpty())

	var cfg types.Config
	Expect(json.Unmarshal(data, &cfg)).To(Succeed())

	units := map[string]string{}
	for _, u := range cfg.Systemd.Units {
		if u.Contents != nil {
			units[u.Name] = *u.Contents
		}
	}

	return units
}

// decodeDataURL decodes the 'data:' URLs Butane generates for inline contents. Butane gzips
// the contents when that makes them smaller, so they are decompressed as Ignition does on boot.
func decodeDataURL(source, compression *string) []byte {
	Expect(source).NotTo(BeNil())

	u, err := dataurl.DecodeString(*source)
	Expect(err).NotTo(HaveOccurred())

	if compression == nil || *compression == "" {
		return u.Data
	}

	Expect(*compression).To(Equal("gzip"))
	r, err := gzip.NewReader(bytes.NewReader(u.Data))
	Expect(err).NotTo(HaveOccurred())
	data, err := io.ReadAll(r)
	Expect(err).NotTo(HaveOccurred())
	return data
}
