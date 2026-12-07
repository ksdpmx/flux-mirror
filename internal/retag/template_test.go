// Copyright 2026 The Flux Authors
// SPDX-License-Identifier: Apache-2.0

package retag

import (
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	. "github.com/onsi/gomega"
)

func TestTemplateRender(t *testing.T) {
	tests := []struct {
		name, template, pattern, source, destination string
	}{
		{
			name:     "original tag",
			template: `{{ .Tag }}-{{ base36 .Epoch }}`,
			source:   "v1.2.3-r1", destination: "v1.2.3-r1-10",
		},
		{
			name:     "named group",
			template: `{{ .Groups.version }}-{{ base36 .Epoch }}`,
			pattern:  `^v?(?P<version>[0-9]+\.[0-9]+\.[0-9]+-r[0-9]+)$`,
			source:   "v1.2.3-r1", destination: "1.2.3-r1-10",
		},
		{
			name:        "group named Tag",
			template:    `{{ .Groups.Tag }}-{{ base36 .Epoch }}`,
			pattern:     `^v(?P<Tag>1\.2\.3)$`,
			source:      "v1.2.3",
			destination: "1.2.3-10",
		},
		{
			name:        "default width keeps seconds format",
			template:    `{{ .Tag }}-t{{ base36pad .Epoch }}`,
			source:      "1.2.3",
			destination: "1.2.3-t0000010",
		},
		{
			name:        "unpadded milliseconds",
			template:    `{{ .Tag }}-t{{ base36 .EpochMs }}`,
			source:      "1.2.3",
			destination: "1.2.3-trs0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			tmpl, err := Parse(tt.template, tt.pattern)
			g.Expect(err).NotTo(HaveOccurred())
			dst, err := tmpl.Render(tt.source, time.Unix(36, 0))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(dst).To(Equal(tt.destination))
		})
	}
}

func TestTemplatePaddedEpochPreservesSemverOrder(t *testing.T) {
	g := NewWithT(t)
	tmpl, err := Parse(`{{ .Tag }}-t{{ base36pad 9 .EpochMs }}`, "")
	g.Expect(err).NotTo(HaveOccurred())
	const firstNineDigitEpoch = 2_821_109_907_456
	var previous *semver.Version
	for _, tc := range []struct {
		epoch int64
		tag   string
	}{
		{36, "1.2.3-t000000010"},
		{1_796_648_410_000, "1.2.3-t0mxda2phs"},
		{firstNineDigitEpoch - 1, "1.2.3-t0zzzzzzzz"},
		{firstNineDigitEpoch, "1.2.3-t100000000"},
	} {
		tag, err := tmpl.Render("1.2.3", time.UnixMilli(tc.epoch))
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(tag).To(Equal(tc.tag))
		v, err := semver.StrictNewVersion(tag)
		g.Expect(err).NotTo(HaveOccurred())
		if previous != nil {
			g.Expect(previous.LessThan(v)).To(BeTrue(), "%s should sort before %s", previous, v)
		}
		previous = v
	}

	const firstTenDigitEpoch = 101_559_956_668_416
	_, err = tmpl.Render("1.2.3", time.UnixMilli(firstTenDigitEpoch))
	g.Expect(err).To(MatchError(ContainSubstring("exceeds 9 base36 digits")))
}

func TestTemplateRejectsUnsupportedAndInvalidValues(t *testing.T) {
	for _, tc := range []struct {
		name, template, pattern string
	}{
		{name: "unknown group", template: `{{ .Groups.version }}`},
		{name: "unknown action", template: `{{ .Epoch }}`},
		{name: "padded timestamp needs Epoch", template: `{{ base36pad .Tag }}`},
		{name: "milliseconds need width", template: `{{ base36pad .EpochMs }}`},
		{name: "width must be numeric", template: `{{ base36pad "9" .EpochMs }}`},
		{name: "width must be positive", template: `{{ base36pad 0 .EpochMs }}`},
		{name: "width cannot exceed OCI tag length", template: `{{ base36pad 129 .EpochMs }}`},
		{name: "pipeline", template: `{{ .Tag | printf "%s" }}`},
		{name: "conditional", template: `{{ if .Tag }}x{{ end }}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			_, err := Parse(tc.template, tc.pattern)
			g.Expect(err).To(HaveOccurred())
		})
	}
	g := NewWithT(t)
	tmpl, err := Parse(`{{ .Tag }}-{{ base36 .Epoch }}`, "")
	g.Expect(err).NotTo(HaveOccurred())
	_, err = tmpl.Render(strings.Repeat("a", 127), time.Unix(36, 0))
	g.Expect(err).To(MatchError(ContainSubstring("invalid OCI tag")))

	tmpl, err = Parse(`{{ .Groups.version }}-{{ base36 .Epoch }}`, `^(?P<version>v)?1$`)
	g.Expect(err).NotTo(HaveOccurred())
	_, err = tmpl.Render("1", time.Unix(36, 0))
	g.Expect(err).To(MatchError(ContainSubstring(`named group "version" is empty`)))
}
