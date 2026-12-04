// Copyright 2026 The Flux Authors
// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	apiv1 "github.com/fluxcd/flux-mirror/api/v1beta2"
)

type stepFunc = StepFunc

func buildSteps(steps ...Step) map[string]Builder {
	builders := make(map[string]Builder, len(steps))
	for i, step := range steps {
		provider := fmt.Sprintf("provider-%d", i)
		captured := step
		builders[provider] = func(apiv1.HookStep) (Step, error) {
			return captured, nil
		}
	}
	return builders
}

func hookConfigs(n int) apiv1.ArtifactHooks {
	config := apiv1.ArtifactHooks{}
	for i := 0; i < n; i++ {
		config.Pre = append(config.Pre, apiv1.HookStep{
			Name:     fmt.Sprintf("step-%d", i),
			Provider: fmt.Sprintf("provider-%d", i),
		})
	}
	return config
}

func TestRunner_OrderedAllowAndDeny(t *testing.T) {
	g := NewWithT(t)
	var ran atomic.Int32
	steps := []Step{
		stepFunc(func(context.Context, Input) (Outcome, error) {
			ran.Add(1)
			return Outcome{Verdict: apiv1.StepVerdictAllow}, nil
		}),
		stepFunc(func(context.Context, Input) (Outcome, error) {
			ran.Add(1)
			return Outcome{Verdict: apiv1.StepVerdictDeny, Reason: "policy"}, nil
		}),
		stepFunc(func(context.Context, Input) (Outcome, error) {
			ran.Add(1)
			return Outcome{Verdict: apiv1.StepVerdictAllow}, nil
		}),
	}
	runner, err := NewRunner(hookConfigs(len(steps)), time.Minute, buildSteps(steps...))
	g.Expect(err).ToNot(HaveOccurred())

	result, err := runner.Run(context.Background(), Input{Digest: "sha256:abc"})
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(ran.Load()).To(Equal(int32(2)))
	g.Expect(result.Terminal).To(Equal(&Terminal{
		Status: apiv1.StatusBlocked,
		Reason: "step-1",
		Digest: "sha256:abc",
	}))
	g.Expect(result.Steps).To(HaveLen(2))
	g.Expect(result.Steps[0].Verdict).To(Equal(apiv1.StepVerdictAllow))
	g.Expect(result.Steps[1].Reason).To(Equal("policy"))
}

func TestRunner_SkipsOnSkipVerdict(t *testing.T) {
	g := NewWithT(t)
	runner, err := NewRunner(hookConfigs(1), time.Minute, buildSteps(stepFunc(
		func(context.Context, Input) (Outcome, error) {
			return Outcome{Verdict: apiv1.StepVerdictSkip, Reason: "deferred"}, nil
		},
	)))
	g.Expect(err).ToNot(HaveOccurred())

	result, err := runner.Run(context.Background(), Input{})
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.Terminal).To(Equal(&Terminal{Status: apiv1.StatusSkipped, Reason: "deferred"}))
}

func TestRunner_RetriesErrorsAndWarns(t *testing.T) {
	g := NewWithT(t)
	config := hookConfigs(2)
	config.Pre[0].Retries = new(1)
	config.Pre[0].OnError = apiv1.HookActionWarn
	var attempts atomic.Int32
	first := stepFunc(func(context.Context, Input) (Outcome, error) {
		attempts.Add(1)
		return Outcome{}, errors.New("temporary")
	})
	second := stepFunc(func(context.Context, Input) (Outcome, error) {
		return Outcome{Verdict: apiv1.StepVerdictAllow}, nil
	})
	runner, err := NewRunner(config, time.Second, buildSteps(first, second))
	g.Expect(err).ToNot(HaveOccurred())

	result, err := runner.Run(context.Background(), Input{})
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(attempts.Load()).To(Equal(int32(2)))
	g.Expect(result.Steps).To(HaveLen(2))
	g.Expect(result.Steps[0].Verdict).To(Equal(apiv1.StepVerdictError))
	g.Expect(result.Steps[0].Error).To(ContainSubstring("temporary"))
	g.Expect(result.Steps[0].Attempts).To(Equal(2))
	g.Expect(result.Steps[0].Continued).To(BeTrue())
	g.Expect(result.Steps[1].Verdict).To(Equal(apiv1.StepVerdictAllow))
	g.Expect(result.Steps[1].Continued).To(BeFalse())
}

func TestRunner_DenyBlocksByDefault(t *testing.T) {
	g := NewWithT(t)
	var ran atomic.Int32
	steps := []Step{
		stepFunc(func(context.Context, Input) (Outcome, error) {
			return Outcome{Verdict: apiv1.StepVerdictDeny, Reason: "policy"}, nil
		}),
		stepFunc(func(context.Context, Input) (Outcome, error) {
			ran.Add(1)
			return Outcome{Verdict: apiv1.StepVerdictAllow}, nil
		}),
	}
	runner, err := NewRunner(hookConfigs(2), time.Second, buildSteps(steps...))
	g.Expect(err).ToNot(HaveOccurred())

	result, err := runner.Run(context.Background(), Input{Digest: "sha256:abc"})
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.Terminal).To(Equal(&Terminal{Status: apiv1.StatusBlocked, Reason: "step-0", Digest: "sha256:abc"}))
	g.Expect(ran.Load()).To(BeZero())
	g.Expect(result.Steps[0].Continued).To(BeFalse())
}

func TestRunner_DenyWithOnDenyWarnContinues(t *testing.T) {
	g := NewWithT(t)
	config := hookConfigs(2)
	config.Pre[0].OnDeny = apiv1.HookActionWarn
	var ran atomic.Int32
	steps := []Step{
		stepFunc(func(context.Context, Input) (Outcome, error) {
			return Outcome{Verdict: apiv1.StepVerdictDeny, Reason: "policy"}, nil
		}),
		stepFunc(func(context.Context, Input) (Outcome, error) {
			ran.Add(1)
			return Outcome{Verdict: apiv1.StepVerdictAllow}, nil
		}),
	}
	runner, err := NewRunner(config, time.Second, buildSteps(steps...))
	g.Expect(err).ToNot(HaveOccurred())

	result, err := runner.Run(context.Background(), Input{Digest: "sha256:abc"})
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.Terminal).To(BeNil())
	g.Expect(ran.Load()).To(Equal(int32(1)))
	g.Expect(result.Steps).To(HaveLen(2))
	g.Expect(result.Steps[0].Verdict).To(Equal(apiv1.StepVerdictDeny))
	g.Expect(result.Steps[0].Reason).To(Equal("policy"))
	g.Expect(result.Steps[0].Continued).To(BeTrue())
}

func TestRunner_OnDenyWarnDoesNotCoverErrors(t *testing.T) {
	g := NewWithT(t)
	config := hookConfigs(1)
	config.Pre[0].OnDeny = apiv1.HookActionWarn
	runner, err := NewRunner(config, time.Second, buildSteps(stepFunc(
		func(context.Context, Input) (Outcome, error) {
			return Outcome{}, Permanent(errors.New("tool crashed"))
		},
	)))
	g.Expect(err).ToNot(HaveOccurred())

	result, err := runner.Run(context.Background(), Input{})
	g.Expect(err).To(MatchError(ContainSubstring("tool crashed")))
	g.Expect(result.Steps[0].Continued).To(BeFalse())
}

func TestRunner_OnErrorWarnDoesNotCoverDeny(t *testing.T) {
	g := NewWithT(t)
	config := hookConfigs(1)
	config.Pre[0].OnError = apiv1.HookActionWarn
	runner, err := NewRunner(config, time.Second, buildSteps(stepFunc(
		func(context.Context, Input) (Outcome, error) {
			return Outcome{Verdict: apiv1.StepVerdictDeny, Reason: "policy"}, nil
		},
	)))
	g.Expect(err).ToNot(HaveOccurred())

	result, err := runner.Run(context.Background(), Input{})
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.Terminal).ToNot(BeNil())
	g.Expect(result.Terminal.Status).To(Equal(apiv1.StatusBlocked))
}

func TestRunner_BlocksOnExhaustedErrorByDefault(t *testing.T) {
	g := NewWithT(t)
	runner, err := NewRunner(hookConfigs(1), time.Second, buildSteps(stepFunc(
		func(context.Context, Input) (Outcome, error) {
			return Outcome{}, Permanent(errors.New("invalid policy"))
		},
	)))
	g.Expect(err).ToNot(HaveOccurred())

	result, err := runner.Run(context.Background(), Input{})
	g.Expect(err).To(MatchError(ContainSubstring("hook step-0: invalid policy")))
	g.Expect(result.Steps).To(HaveLen(1))
	g.Expect(result.Steps[0].Verdict).To(Equal(apiv1.StepVerdictError))
	g.Expect(result.Steps[0].Attempts).To(Equal(1))
}

func TestRunner_EnforcesConcurrency(t *testing.T) {
	g := NewWithT(t)
	concurrency := 1
	config := hookConfigs(1)
	config.Pre[0].Concurrency = &concurrency
	var active, maxActive atomic.Int32
	step := stepFunc(func(context.Context, Input) (Outcome, error) {
		current := active.Add(1)
		for {
			max := maxActive.Load()
			if current <= max || maxActive.CompareAndSwap(max, current) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		active.Add(-1)
		return Outcome{Verdict: apiv1.StepVerdictAllow}, nil
	})
	runner, err := NewRunner(config, time.Second, buildSteps(step))
	g.Expect(err).ToNot(HaveOccurred())

	var done atomic.Int32
	for i := 0; i < 4; i++ {
		go func() {
			_, _ = runner.Run(context.Background(), Input{})
			done.Add(1)
		}()
	}
	deadline := time.After(time.Second)
	for done.Load() < 4 {
		select {
		case <-deadline:
			t.Fatal("hook runs did not complete")
		case <-time.After(time.Millisecond):
		}
	}
	g.Expect(maxActive.Load()).To(Equal(int32(1)))
}

// Queuing longer than the execution budget must neither expire the unit nor
// appear in its reported execution time.
func TestRunner_QueueDoesNotConsumeTimeoutOrDuration(t *testing.T) {
	g := NewWithT(t)
	runner, err := NewRunner(hookConfigs(1), 100*time.Millisecond, buildSteps(stepFunc(
		func(ctx context.Context, _ Input) (Outcome, error) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) < 50*time.Millisecond {
				return Outcome{}, errors.New("execution budget consumed by queue")
			}
			return Outcome{Verdict: apiv1.StepVerdictAllow}, nil
		},
	)))
	g.Expect(err).ToNot(HaveOccurred())
	slot := runner.steps[0].semaphore
	slot <- struct{}{}
	done := make(chan struct{})
	var result Result
	go func() { result, err = runner.Run(context.Background(), Input{}); close(done) }()
	select {
	case <-done:
		t.Fatal("queued hook expired before obtaining a slot")
	case <-time.After(250 * time.Millisecond):
	}
	<-slot
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("hook did not finish")
	}
	g.Expect(err).ToNot(HaveOccurred())
	duration, err := time.ParseDuration(result.Steps[0].Duration)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(duration).To(BeNumerically("<", 100*time.Millisecond))
}

func TestRunner_QueuedUnitHonorsParentCancellation(t *testing.T) {
	g := NewWithT(t)
	runner, err := NewRunner(hookConfigs(1), time.Second, buildSteps(stepFunc(
		func(context.Context, Input) (Outcome, error) { t.Error("queued unit executed"); return Outcome{}, nil },
	)))
	g.Expect(err).ToNot(HaveOccurred())
	runner.steps[0].semaphore <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = runner.Run(ctx, Input{})
	g.Expect(err).To(HaveOccurred())
}

func TestRunner_ExecutionStillTimesOut(t *testing.T) {
	g := NewWithT(t)
	runner, err := NewRunner(hookConfigs(1), 20*time.Millisecond, buildSteps(stepFunc(
		func(ctx context.Context, _ Input) (Outcome, error) { <-ctx.Done(); return Outcome{}, ctx.Err() },
	)))
	g.Expect(err).ToNot(HaveOccurred())
	_, err = runner.Run(context.Background(), Input{})
	g.Expect(errors.Is(err, context.DeadlineExceeded)).To(BeTrue())
}

func TestActiveClock_OverlappingUnitsCountOnce(t *testing.T) {
	var clock activeClock
	clock.begin()
	clock.begin()
	time.Sleep(20 * time.Millisecond)
	clock.end()
	clock.end()
	if clock.elapsed < 20*time.Millisecond || clock.active != 0 {
		t.Fatalf("invalid elapsed time %s or active count %d", clock.elapsed, clock.active)
	}
	before := clock.elapsed
	time.Sleep(20 * time.Millisecond)
	clock.begin()
	clock.end()
	if clock.elapsed-before >= 20*time.Millisecond {
		t.Fatal("idle time counted as execution")
	}
}
