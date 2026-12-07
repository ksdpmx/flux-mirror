// Copyright 2026 The Flux Authors
// SPDX-License-Identifier: Apache-2.0

package artifacts

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
	. "github.com/onsi/gomega"

	apiv1 "github.com/fluxcd/flux-mirror/api/v1beta2"
	"github.com/fluxcd/flux-mirror/internal/hooks"
	"github.com/fluxcd/flux-mirror/internal/oci"
	"github.com/fluxcd/flux-mirror/internal/sync"
	"github.com/fluxcd/flux-mirror/internal/testregistry"
)

func TestRetagHistoryAndHooks(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-src"), repo("retag-dst")
	testregistry.PushImage(t, src+":v1.2.3-r1")
	client := oci.NewClient(oci.Insecure())
	entry := testHookEntry(src, dst)
	entry.Selector.Regex = &apiv1.RegexFilter{Pattern: `^v(?P<version>1\.2\.3-r1)$`}
	entry.Retag = &apiv1.RetagConfig{Template: `{{ .Groups.version }}-{{ base36 .Epoch }}`}
	var calls atomic.Int32
	var lastDestination string
	builders := map[string]hooks.Builder{
		apiv1.HookProviderCosign: func(apiv1.HookStep) (hooks.Step, error) {
			return testHookStep(func(_ context.Context, input hooks.Input) (hooks.Outcome, error) {
				calls.Add(1)
				lastDestination = input.Destination
				return hooks.Outcome{Verdict: apiv1.StepVerdictAllow}, nil
			}), nil
		},
	}
	run := func(epoch int64, dryRun bool) apiv1.EntryResult {
		mirror := New(client, entry, Options{
			Epoch: time.Unix(epoch, 0), DryRun: dryRun, HookBuilders: builders,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		result, err := newRunner().Run(ctx, []sync.EntryMirror{mirror})
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result.Entries).To(HaveLen(1))
		g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryCompleted), result.Entries[0].Error)
		return result.Entries[0]
	}

	first := run(36, false)
	g.Expect(first.Tags[0].Status).To(Equal(apiv1.StatusCopied))
	g.Expect(first.Tags[0].DestinationTag).To(Equal("1.2.3-r1-10"))
	report, err := json.Marshal(sync.NewReport("test", time.Now(), sync.Result{Entries: []apiv1.EntryResult{first}}))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(string(report)).To(ContainSubstring(`"destinationTag":"1.2.3-r1-10"`))
	g.Expect(lastDestination).To(Equal(dst + ":1.2.3-r1-10"))
	g.Expect(calls.Load()).To(Equal(int32(1)))

	second := run(72, false)
	g.Expect(second.Tags[0].Status).To(Equal(apiv1.StatusSkipped))
	g.Expect(second.Tags[0].DestinationTag).To(Equal("1.2.3-r1-10"))
	g.Expect(second.Tags[0].Steps).To(HaveLen(1))
	g.Expect(second.Tags[0].Steps[0].Verdict).To(Equal(apiv1.StepVerdictSkip))
	g.Expect(calls.Load()).To(Equal(int32(1)))

	testregistry.PushImage(t, src+":v1.2.3-r1")
	dry := run(108, true)
	g.Expect(dry.Tags[0].Status).To(Equal(apiv1.StatusWouldCopy))
	g.Expect(dry.Tags[0].DestinationTag).To(Equal("1.2.3-r1-30"))
	g.Expect(calls.Load()).To(Equal(int32(1)))

	third := run(108, false)
	g.Expect(third.Tags[0].Status).To(Equal(apiv1.StatusCopied))
	g.Expect(third.Tags[0].DestinationTag).To(Equal("1.2.3-r1-30"))
	g.Expect(calls.Load()).To(Equal(int32(2)))
}

func TestRetagSkipsExistingUnretaggedDestination(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-existing-src"), repo("retag-existing-dst")
	testregistry.PushImage(t, src+":v1.14.7-eks-1-36-latest")
	client := oci.NewClient(oci.Insecure())
	entry := apiv1.ArtifactEntry{
		Source:      src,
		Destination: dst,
		Selector:    apiv1.Selector{Tags: []string{"v1.14.7-eks-1-36-latest"}},
	}
	run := func() apiv1.EntryResult {
		result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0)})})
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryCompleted), result.Entries[0].Error)
		return result.Entries[0]
	}
	g.Expect(run().Tags[0].Status).To(Equal(apiv1.StatusCopied))
	entry.Retag = &apiv1.RetagConfig{Template: `{{ .Tag }}-{{ base36 .Epoch }}`}
	row := run().Tags[0]
	g.Expect(row.Status).To(Equal(apiv1.StatusSkipped))
	g.Expect(row.DestinationTag).To(Equal("v1.14.7-eks-1-36-latest"))
}

func TestRetagCopiesWhenOriginalDestinationDigestDiffers(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-original-drift-src"), repo("retag-original-drift-dst")
	testregistry.PushImage(t, src+":1.2.3")
	oldDigest := testregistry.PushImage(t, dst+":1.2.3")
	client := oci.NewClient(oci.Insecure())
	entry := apiv1.ArtifactEntry{
		Source:      src,
		Destination: dst,
		Selector:    apiv1.Selector{Tags: []string{"1.2.3"}},
		Retag:       &apiv1.RetagConfig{Template: `{{ .Tag }}-{{ base36 .Epoch }}`},
	}
	result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0)})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryCompleted), result.Entries[0].Error)
	g.Expect(result.Entries[0].Tags[0].Status).To(Equal(apiv1.StatusCopied))
	g.Expect(result.Entries[0].Tags[0].DestinationTag).To(Equal("1.2.3-10"))
	cmp, err := client.CompareWithKnownSrc(ctx, oldDigest, dst+":1.2.3")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(cmp.State).To(Equal(oci.StateEqual))
}

func TestRetagSkipsUnrelatedTagWithSameDigest(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-unrelated-src"), repo("retag-unrelated-dst")
	testregistry.PushImage(t, src+":1.2.3")
	client := oci.NewClient(oci.Insecure())
	g.Expect(client.CopyTag(ctx, src+":1.2.3", dst+":unrelated", 1)).To(Succeed())
	entry := testHookEntry(src, dst)
	entry.Selector = apiv1.Selector{Tags: []string{"1.2.3"}}
	entry.Retag = &apiv1.RetagConfig{Template: `{{ .Tag }}-{{ base36 .Epoch }}`}
	var calls atomic.Int32
	builders := map[string]hooks.Builder{
		apiv1.HookProviderCosign: func(apiv1.HookStep) (hooks.Step, error) {
			return testHookStep(func(context.Context, hooks.Input) (hooks.Outcome, error) {
				calls.Add(1)
				return hooks.Outcome{Verdict: apiv1.StepVerdictDeny}, nil
			}), nil
		},
	}
	result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0), HookBuilders: builders})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryCompleted), result.Entries[0].Error)
	g.Expect(result.Entries[0].Tags[0].Status).To(Equal(apiv1.StatusSkipped))
	g.Expect(result.Entries[0].Tags[0].DestinationTag).To(Equal("unrelated"))
	g.Expect(calls.Load()).To(BeZero())
	g.Expect(result.Entries[0].Tags[0].Steps[0].Verdict).To(Equal(apiv1.StepVerdictSkip))
}

func TestRetagBackfillsReferrersForExistingDigest(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-ref-src"), repo("retag-ref-dst")
	subjectDigest := testregistry.PushImage(t, src+":1.2.3")
	subjectHash, err := v1.NewHash(subjectDigest)
	g.Expect(err).NotTo(HaveOccurred())
	sbom := testregistry.PushReferrer(t, src, v1.Descriptor{
		MediaType: types.OCIManifestSchema1,
		Digest:    subjectHash,
	}, "application/spdx+json")
	client := oci.NewClient(oci.Insecure())
	g.Expect(client.CopyTag(ctx, src+":1.2.3", dst+":1.2.3-old", 1)).To(Succeed())
	entry := apiv1.ArtifactEntry{
		Source:           src,
		Destination:      dst,
		Selector:         apiv1.Selector{Tags: []string{"1.2.3"}},
		Retag:            &apiv1.RetagConfig{Template: `{{ .Tag }}-{{ base36 .Epoch }}`},
		IncludeReferrers: true,
	}
	run := func(dryRun bool) apiv1.ReferrerResult {
		result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0), DryRun: dryRun})})
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result.HasFailures()).To(BeFalse(), result.Entries)
		g.Expect(result.Entries[0].Tags).To(HaveLen(1))
		row := result.Entries[0].Tags[0]
		g.Expect(row.Status).To(Equal(apiv1.StatusSkipped))
		g.Expect(row.Reason).To(Equal(apiv1.ReasonUpToDate))
		g.Expect(row.DestinationTag).To(Equal("1.2.3-old"))
		g.Expect(row.Referrers).To(HaveLen(1))
		g.Expect(row.Referrers[0].Digest).To(Equal(sbom.String()))
		return row.Referrers[0]
	}

	g.Expect(run(true).Status).To(Equal(apiv1.StatusWouldCopy))
	g.Expect(run(false).Status).To(Equal(apiv1.StatusCopied))
	g.Expect(run(false).Status).To(Equal(apiv1.StatusSkipped))
	tags, err := client.ListDestinationTags(ctx, dst)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(tags).NotTo(ContainElement("1.2.3-10"))
	refs, err := client.SnapshotReferrers(ctx, dst, subjectDigest)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(refs).To(ConsistOf(oci.Referrer{Digest: sbom.String(), ArtifactType: "application/spdx+json"}))
}

func TestRetagCopiesSelectedTagsWithSameDigestWhenDestinationEmpty(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-same-run-src"), repo("retag-same-run-dst")
	testregistry.PushImage(t, src+":1.2.3")
	client := oci.NewClient(oci.Insecure())
	g.Expect(client.CopyTag(ctx, src+":1.2.3", src+":v1.2.3", 1)).To(Succeed())
	entry := apiv1.ArtifactEntry{
		Source:      src,
		Destination: dst,
		Selector:    apiv1.Selector{Tags: []string{"1.2.3", "v1.2.3"}},
		Retag:       &apiv1.RetagConfig{Template: `{{ .Tag }}-{{ base36 .Epoch }}`},
	}
	result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0)})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryCompleted), result.Entries[0].Error)
	g.Expect(tagsWithStatus(result.Entries[0], apiv1.StatusCopied)).To(HaveLen(2))
}

func TestRetagSkipsExistingDigestBeforeMappingCollision(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-skip-collision-src"), repo("retag-skip-collision-dst")
	testregistry.PushImage(t, src+":1.2.3")
	client := oci.NewClient(oci.Insecure())
	g.Expect(client.CopyTag(ctx, src+":1.2.3", src+":v1.2.3", 1)).To(Succeed())
	g.Expect(client.CopyTag(ctx, src+":1.2.3", dst+":unrelated", 1)).To(Succeed())
	entry := apiv1.ArtifactEntry{
		Source: src, Destination: dst,
		Selector: apiv1.Selector{Regex: &apiv1.RegexFilter{Pattern: `^v?(?P<version>1\.2\.3)$`}, Limit: new(0)},
		Retag:    &apiv1.RetagConfig{Template: `{{ .Groups.version }}-{{ base36 .Epoch }}`},
	}
	result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0)})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryCompleted), result.Entries[0].Error)
	g.Expect(tagsWithStatus(result.Entries[0], apiv1.StatusSkipped)).To(HaveLen(2))
}

func TestRetagLooksUpEachDestinationTagAtMostOnce(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-lookup-src"), repo("retag-lookup-dst")
	testregistry.PushImage(t, src+":1.2.3")
	testregistry.PushImage(t, src+":1.2.4")
	client := oci.NewClient(oci.Insecure())
	g.Expect(client.CopyTag(ctx, src+":1.2.4", dst+":a", 1)).To(Succeed())
	g.Expect(client.CopyTag(ctx, src+":1.2.4", dst+":b", 1)).To(Succeed())
	g.Expect(client.CopyTag(ctx, src+":1.2.3", dst+":c", 1)).To(Succeed())
	testregistry.PushImage(t, dst+":z")
	entry := apiv1.ArtifactEntry{
		Source:      src,
		Destination: dst,
		Selector:    apiv1.Selector{Tags: []string{"1.2.3", "1.2.4"}},
		Retag:       &apiv1.RetagConfig{Template: `{{ .Tag }}-{{ base36 .Epoch }}`},
	}
	transport := &recordManifestHeads{}
	client = oci.NewClient(oci.Insecure(), oci.WithDestinationTransport(transport))
	plan, err := New(client, entry, Options{Epoch: time.Unix(36, 0)}).Plan(ctx)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(plan.Jobs).To(HaveLen(2))
	g.Expect(plan.Jobs[0].DestinationTag).To(Equal("c"))
	g.Expect(plan.Jobs[1].DestinationTag).To(Equal("a"))
	g.Expect(transport.tags).To(Equal([]string{"a", "b", "c"}))
}

type recordManifestHeads struct {
	tags []string
}

func (r *recordManifestHeads) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, tag, ok := strings.Cut(req.URL.Path, "/manifests/"); ok && req.Method == http.MethodHead {
		r.tags = append(r.tags, tag)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func TestRetagExistingGeneratedTagDrift(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-drift-src"), repo("retag-drift-dst")
	subjectDigest := testregistry.PushImage(t, src+":1.2.3")
	subjectHash, err := v1.NewHash(subjectDigest)
	g.Expect(err).NotTo(HaveOccurred())
	sbom := testregistry.PushReferrer(t, src, v1.Descriptor{
		MediaType: types.OCIManifestSchema1,
		Digest:    subjectHash,
	}, "application/spdx+json")
	testregistry.PushImage(t, dst+":1.2.3-10")
	client := oci.NewClient(oci.Insecure())
	entry := apiv1.ArtifactEntry{
		Source: src, Destination: dst,
		Selector:         apiv1.Selector{Tags: []string{"1.2.3"}},
		Retag:            &apiv1.RetagConfig{Template: `{{ .Tag }}-{{ base36 .Epoch }}`},
		IncludeReferrers: true,
	}
	result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0)})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.Entries[0].Tags[0].Status).To(Equal(apiv1.StatusDrifted))
	g.Expect(result.Entries[0].Tags[0].DestinationTag).To(Equal("1.2.3-10"))
	g.Expect(result.Entries[0].Tags[0].Referrers).To(BeEmpty())
	cmp, err := client.CompareWithKnownSrc(ctx, sbom.String(), dst+"@"+sbom.String())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(cmp.State).To(Equal(oci.StateMissing))
}

func TestRetagRejectsOverwriteOfReusedTag(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-overwrite-reused-src"), repo("retag-overwrite-reused-dst")
	reusedDigest := testregistry.PushImage(t, src+":reused")
	testregistry.PushImage(t, src+":incoming")
	client := oci.NewClient(oci.Insecure())
	g.Expect(client.CopyTag(ctx, src+":reused", dst+":shared", 1)).To(Succeed())
	entry := apiv1.ArtifactEntry{
		Source: src, Destination: dst,
		Selector: apiv1.Selector{Tags: []string{"incoming", "reused"}},
		Retag:    &apiv1.RetagConfig{Template: "shared"},
	}
	result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(tagsWithStatus(result.Entries[0], apiv1.StatusDrifted)).To(HaveLen(1))
	g.Expect(tagsWithStatus(result.Entries[0], apiv1.StatusSkipped)).To(HaveLen(1))

	entry.Overwrite = true
	result, err = newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryFailed))
	g.Expect(result.Entries[0].Error).To(ContainSubstring(`destination tag "shared" reused by source tag "reused"`))
	cmp, err := client.CompareWithKnownSrc(ctx, reusedDigest, dst+":shared")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(cmp.State).To(Equal(oci.StateEqual))
}

func TestRetagRechecksReusedTagAtExecution(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-recheck-src"), repo("retag-recheck-dst")
	digest := testregistry.PushImage(t, src+":1.2.3")
	client := oci.NewClient(oci.Insecure())
	g.Expect(client.CopyTag(ctx, src+":1.2.3", dst+":shared", 1)).To(Succeed())
	entry := apiv1.ArtifactEntry{
		Source: src, Destination: dst,
		Selector: apiv1.Selector{Tags: []string{"1.2.3"}},
		Retag:    &apiv1.RetagConfig{Template: `{{ .Tag }}-mirror`},
	}
	plan, err := New(client, entry, Options{}).Plan(ctx)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(plan.Jobs).To(HaveLen(1))
	g.Expect(plan.Jobs[0].DestinationTag).To(Equal("shared"))
	g.Expect(testregistry.PushImage(t, dst+":shared")).NotTo(Equal(digest))

	result, err := plan.Jobs[0].Run(ctx)
	g.Expect(err).To(MatchError(ContainSubstring("changed since comparison")))
	g.Expect(result.Digest).To(Equal(digest))
	g.Expect(result.Status).NotTo(Equal(apiv1.StatusSkipped))
}

func TestRetagCollisionBeforeCopy(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-collision-src"), repo("retag-collision-dst")
	testregistry.PushImage(t, src+":v1.2.3")
	client := oci.NewClient(oci.Insecure())
	g.Expect(client.CopyTag(ctx, src+":v1.2.3", src+":1.2.3", 1)).To(Succeed())
	entry := apiv1.ArtifactEntry{
		Source: src, Destination: dst,
		Selector: apiv1.Selector{Regex: &apiv1.RegexFilter{Pattern: `^v?(?P<version>1\.2\.3)$`}, Limit: new(0)},
		Retag:    &apiv1.RetagConfig{Template: `{{ .Groups.version }}-{{ base36 .Epoch }}`},
	}
	result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0)})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryFailed))
	g.Expect(result.Entries[0].Error).To(ContainSubstring("retag collision"))
	cmp, err := client.Compare(ctx, src+":1.2.3", dst+":1.2.3-10")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(cmp.State).To(Equal(oci.StateMissing))
}

func TestRetagUsesDestinationTransportForHistory(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-transport-src"), repo("retag-transport-dst")
	testregistry.PushImage(t, src+":1.2.3")
	client := oci.NewClient(oci.Insecure(), oci.WithSourceTransport(noListTransport{}))
	entry := apiv1.ArtifactEntry{
		Source: src, Destination: dst,
		Selector: apiv1.Selector{Tags: []string{"1.2.3"}},
		Retag:    &apiv1.RetagConfig{Template: `{{ .Tag }}-{{ base36 .Epoch }}`},
	}

	result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0)})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryCompleted), result.Entries[0].Error)
	g.Expect(result.Entries[0].Tags[0].Status).To(Equal(apiv1.StatusCopied))
}

type rejectTagListTransport struct{}

func (rejectTagListTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/tags/list") {
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("forbidden")),
			Request:    req,
		}, nil
	}
	return http.DefaultTransport.RoundTrip(req)
}

func TestRetagHistoryListingFailureDoesNotCopy(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	src, dst := repo("retag-forbidden-src"), repo("retag-forbidden-dst")
	testregistry.PushImage(t, src+":1.2.3")
	client := oci.NewClient(oci.Insecure(), oci.WithDestinationTransport(rejectTagListTransport{}))
	entry := apiv1.ArtifactEntry{
		Source: src, Destination: dst,
		Selector: apiv1.Selector{Tags: []string{"1.2.3"}},
		Retag:    &apiv1.RetagConfig{Template: `{{ .Tag }}-{{ base36 .Epoch }}`},
	}
	result, err := newRunner().Run(ctx, []sync.EntryMirror{New(client, entry, Options{Epoch: time.Unix(36, 0)})})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.Entries[0].Status).To(Equal(apiv1.EntryFailed))
	g.Expect(result.Entries[0].Error).To(ContainSubstring("list destination tags"))
	cmp, err := oci.NewClient(oci.Insecure()).Compare(ctx, src+":1.2.3", dst+":1.2.3-10")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(cmp.State).To(Equal(oci.StateMissing))
}
