// Copyright 2026 The Flux Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	apiv1 "github.com/fluxcd/flux-mirror/api/v1beta2"
	"github.com/fluxcd/flux-mirror/internal/oci"
	"github.com/fluxcd/flux-mirror/internal/testregistry"
)

func TestSyncRetag(t *testing.T) {
	g := NewWithT(t)
	defer resetCmdArgs()
	ensureRegistry(t)
	src := dockerReg + "/retag-cli-src-" + testregistry.RandSuffix()
	dst := dockerReg + "/retag-cli-dst-" + testregistry.RandSuffix()
	testregistry.PushImage(t, src+":v1.2.3-r1")
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := fmt.Sprintf(`apiVersion: mirror.plugin.fluxcd.io/v1beta2
kind: Config
artifacts:
  - source: %s
    destination: %s
    selector:
      regex:
        pattern: '^v(?P<version>1\.2\.3-r1)$'
        extract: '$version'
      semver: ">=1.2.3-0"
    retag:
      template: '{{ .Groups.version }}-s{{ base36pad .Epoch }}-m{{ base36pad 9 .EpochMs }}'
`, src, dst)
	g.Expect(os.WriteFile(path, []byte(body), 0o600)).To(Succeed())
	t.Setenv("FLUX_MIRROR_CONFIG", "")

	run := func() apiv1.TagResult {
		out, err := executeCommand([]string{"sync", path, "--insecure", "-o", "json"})
		g.Expect(err).NotTo(HaveOccurred(), out)
		var report apiv1.Report
		g.Expect(json.Unmarshal([]byte(out), &report)).To(Succeed())
		g.Expect(report.Report.Results).To(HaveLen(1))
		g.Expect(report.Report.Results[0].Tags).To(HaveLen(1))
		return report.Report.Results[0].Tags[0]
	}

	start := time.Now().UnixMilli()
	first := run()
	end := time.Now().UnixMilli()
	g.Expect(first.Status).To(Equal(apiv1.StatusCopied))
	g.Expect(first.DestinationTag).To(MatchRegexp(`^1\.2\.3-r1-s[0-9a-z]{7}-m[0-9a-z]{9}$`))
	seconds, millis, _ := strings.Cut(strings.TrimPrefix(first.DestinationTag, "1.2.3-r1-s"), "-m")
	epochSeconds, err := strconv.ParseInt(seconds, 36, 64)
	g.Expect(err).NotTo(HaveOccurred())
	epochMillis, err := strconv.ParseInt(millis, 36, 64)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(epochMillis).To(BeNumerically(">=", start))
	g.Expect(epochMillis).To(BeNumerically("<=", end))
	g.Expect(epochMillis / 1000).To(Equal(epochSeconds))
	second := run()
	g.Expect(second.Status).To(Equal(apiv1.StatusSkipped))
	g.Expect(second.DestinationTag).To(Equal(first.DestinationTag))
}

func TestSyncRetagExistingDigest(t *testing.T) {
	for _, destinationTag := range []string{"v1.14.7-eks-1-36-latest", "unrelated"} {
		t.Run(destinationTag, func(t *testing.T) {
			g := NewWithT(t)
			defer resetCmdArgs()
			ensureRegistry(t)
			src := dockerReg + "/retag-original-src-" + testregistry.RandSuffix()
			dst := dockerReg + "/retag-original-dst-" + testregistry.RandSuffix()
			tag := "v1.14.7-eks-1-36-latest"
			testregistry.PushImage(t, src+":"+tag)
			g.Expect(oci.NewClient(oci.Insecure()).CopyTag(context.Background(), src+":"+tag, dst+":"+destinationTag, 1)).To(Succeed())
			path := filepath.Join(t.TempDir(), "config.yaml")
			body := fmt.Sprintf(`apiVersion: mirror.plugin.fluxcd.io/v1beta2
kind: Config
artifacts:
  - source: %s
    destination: %s
    selector:
      tags: [%s]
    retag:
      template: '{{ .Tag }}-{{ base36 .Epoch }}'
`, src, dst, tag)
			g.Expect(os.WriteFile(path, []byte(body), 0o600)).To(Succeed())
			t.Setenv("FLUX_MIRROR_CONFIG", "")
			out, err := executeCommand([]string{"sync", path, "--insecure", "-o", "json"})
			g.Expect(err).NotTo(HaveOccurred(), out)
			var report apiv1.Report
			g.Expect(json.Unmarshal([]byte(out), &report)).To(Succeed())
			g.Expect(report.Report.Results).To(HaveLen(1))
			g.Expect(report.Report.Results[0].Tags).To(HaveLen(1))
			g.Expect(report.Report.Results[0].Tags[0].Status).To(Equal(apiv1.StatusSkipped))
			g.Expect(report.Report.Results[0].Tags[0].DestinationTag).To(Equal(destinationTag))
		})
	}
}
