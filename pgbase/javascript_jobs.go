package pgbase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/jsvm"
)

// javaScriptJobAdmissionTimeout lets a scheduled job wait for a busy runtime
// longer than an HTTP route would before failing with js_busy.
const javaScriptJobAdmissionTimeout = 5 * time.Second

type javaScriptJobRun struct {
	JobID           string `json:"jobId"`
	Name            string `json:"name"`
	FenceGeneration int64  `json:"fenceGeneration"`
	RunKey          string `json:"runKey"`
	ScheduledAt     string `json:"scheduledAt"`
	OccurrenceKey   string `json:"occurrenceKey"`
}

func installJavaScriptJobs(options *Options, runtime *javaScriptRuntime) error {
	if runtime == nil {
		return nil
	}
	descriptors := runtime.bundle.Manifest().Jobs
	if len(descriptors) == 0 {
		return nil
	}
	if !options.JobsEnabled {
		return errors.New("JavaScript jobs require JobsEnabled")
	}
	jobs := append([]ScheduledJob(nil), options.Jobs...)
	for _, descriptor := range descriptors {
		descriptor := descriptor
		// A job is bounded by its scheduler deadline, not the short default
		// meant for HTTP routes and hooks: it runs until the runtime maximum
		// unless the manifest asks for less.
		timeout := runtime.options.MaximumTimeout
		if descriptor.TimeoutMs != 0 {
			timeout = time.Duration(descriptor.TimeoutMs) * time.Millisecond
			if timeout > runtime.options.MaximumTimeout {
				return fmt.Errorf("JavaScript job %q timeoutMs exceeds the maximum timeout %s", descriptor.Name, runtime.options.MaximumTimeout)
			}
		}
		subject := runtime.options.JobServiceSubjects[descriptor.Name]
		if subject == [16]byte{} {
			return fmt.Errorf("JavaScript job %q requires JobServiceSubjects entry", descriptor.Name)
		}
		jobs = append(jobs, ScheduledJob{Name: descriptor.Name, Schedule: descriptor.Schedule, Timezone: descriptor.Timezone,
			Handler: func(ctx context.Context, run JobRun) error {
				input, err := json.Marshal(javaScriptJobRun{JobID: run.JobID.String(), Name: run.Name,
					FenceGeneration: run.FenceGeneration, RunKey: run.RunKey(), ScheduledAt: run.ScheduledAt.UTC().Format(time.RFC3339Nano), OccurrenceKey: run.OccurrenceKey()})
				if err != nil {
					return err
				}
				_, err = runtime.engine.Invoke(ctx, jsvm.Invocation{Handler: descriptor.Handler, Capabilities: descriptor.Capabilities,
					Timeout: timeout, AdmissionTimeout: javaScriptJobAdmissionTimeout,
					Input: input, Host: namespacedHost(runtime.bridge.forSubject(identity.Subject{Kind: identity.Service, ID: subject}, fmt.Sprintf("job-%s-%d", run.JobID, run.FenceGeneration)), descriptor.Handler.Module)})
				return err
			},
		})
	}
	if err := validateScheduledJobs(jobs); err != nil {
		return fmt.Errorf("JavaScript jobs: %w", err)
	}
	options.Jobs = jobs
	return nil
}
