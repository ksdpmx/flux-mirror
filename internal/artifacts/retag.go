// Copyright 2026 The Flux Authors
// SPDX-License-Identifier: Apache-2.0

package artifacts

import (
	"context"
	"fmt"
	"sort"

	apiv1 "github.com/fluxcd/flux-mirror/api/v1beta2"
	"github.com/fluxcd/flux-mirror/internal/oci"
	"github.com/fluxcd/flux-mirror/internal/retag"
	"github.com/fluxcd/flux-mirror/internal/sync"
)

type retagPlan struct {
	template        *retag.Template
	destinationTags []string
}

func (m *mirror) planRetags(ctx context.Context, tags []string) (*retagPlan, error) {
	if m.entry.Retag == nil {
		return nil, nil
	}
	if m.entry.EffectiveDestinationType() != apiv1.DestinationTypeOCI {
		return nil, fmt.Errorf("retag requires an OCI destination")
	}
	pattern := ""
	if m.entry.Selector.Regex != nil {
		pattern = m.entry.Selector.Regex.Pattern
	}
	tmpl, err := retag.Parse(m.entry.Retag.Template, pattern)
	if err != nil {
		return nil, fmt.Errorf("retag: %w", err)
	}
	p := &retagPlan{template: tmpl}
	if len(tags) > 0 {
		p.destinationTags, err = m.client.ListDestinationTags(ctx, m.entry.Destination)
		if err != nil {
			return nil, err
		}
		sort.Strings(p.destinationTags)
	}
	return p, nil
}

func (m *mirror) matchDestinationDigests(ctx context.Context, p *retagPlan, jobs []*tagJob) error {
	if p == nil {
		return nil
	}
	// Resolve tags lazily in sorted order. Later source tags reuse the first
	// match for each digest and resume scanning only the unchecked suffix.
	unchecked := p.destinationTags
	firstTagByDigest := make(map[string]string)
	for _, job := range jobs {
		if job == nil {
			continue
		}
		if job.srcDigest == "" {
			digest, err := m.client.Digest(ctx, job.src)
			if err != nil {
				return fmt.Errorf("resolve source digest for retag %s: %w", job.src, err)
			}
			job.srcDigest = digest
		}
		for len(unchecked) > 0 && firstTagByDigest[job.srcDigest] == "" {
			candidate := unchecked[0]
			unchecked = unchecked[1:]
			dst := m.entry.Destination + ":" + candidate
			cmp, err := m.client.CompareWithKnownSrc(ctx, job.srcDigest, dst)
			if err != nil {
				return fmt.Errorf("compare destination digest %s: %w", dst, err)
			}
			if cmp.DstDigest != "" && firstTagByDigest[cmp.DstDigest] == "" {
				firstTagByDigest[cmp.DstDigest] = candidate
			}
		}
		if tag := firstTagByDigest[job.srcDigest]; tag != "" {
			job.reusedTag = tag
			job.dst = m.entry.Destination + ":" + tag
		}
	}
	return nil
}

func (m *mirror) assignRetags(p *retagPlan, jobs []*tagJob) ([]string, error) {
	if p == nil {
		return nil, nil
	}
	tags := make([]string, len(jobs))
	reused := make(map[string]*tagJob)
	for _, job := range jobs {
		if job != nil && job.reusedTag != "" {
			reused[job.reusedTag] = job
		}
	}
	seen := make(map[string]string, len(jobs))
	for i, job := range jobs {
		if job == nil {
			continue
		}
		if job.reusedTag != "" {
			tags[i] = job.reusedTag
			continue
		}
		tag, err := p.template.Render(job.tag, m.opts.Epoch)
		if err != nil {
			return nil, fmt.Errorf("retag: %w", err)
		}
		if other := reused[tag]; job.overwrite && other != nil && other.srcDigest != job.srcDigest {
			return nil, fmt.Errorf("retag collision: source tag %q would overwrite destination tag %q reused by source tag %q", job.tag, tag, other.tag)
		}
		if prior, ok := seen[tag]; ok {
			return nil, fmt.Errorf("retag collision: source tags %q and %q map to %q", prior, job.tag, tag)
		}
		seen[tag] = job.tag
		tags[i] = tag
		job.dst = m.entry.Destination + ":" + tag
	}
	return tags, nil
}

// runReusedTag syncs referrers for a subject already present in the destination.
func (m *mirror) runReusedTag(ctx context.Context, job *tagJob) (sync.JobResult, error) {
	result := sync.JobResult{Digest: job.srcDigest}
	cmp, err := m.client.CompareWithKnownSrc(ctx, job.srcDigest, job.dst)
	if err != nil {
		return result, fmt.Errorf("recheck reused destination tag %s: %w", job.dst, err)
	}
	if cmp.State != oci.StateEqual {
		return result, fmt.Errorf("reused destination tag %s changed since planning (expected %s, found %q, state %s)",
			job.dst, job.srcDigest, cmp.DstDigest, cmp.State)
	}
	result.Status = apiv1.StatusSkipped
	result.Reason = apiv1.ReasonUpToDate
	if m.hooks != nil {
		result.Steps = m.hooks.SkippedSteps(apiv1.ReasonUpToDate)
	}
	if len(job.refs) == 0 {
		return result, nil
	}
	refs, err := m.mirrorReferrers(ctx, job.refs, job.overwrite)
	result.Referrers = refs
	return result, err
}
