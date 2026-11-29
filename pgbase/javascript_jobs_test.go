package pgbase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/jsvm"
)

func TestInstallJavaScriptJobsRequiresServiceSubjectAndInvokesHandler(t *testing.T) {
	directory := t.TempDir()
	writeJavaScriptFixture(t, directory, `{
 "format":"pgbase.scripts/v1",
 "jobs":[{"name":"cleanup","schedule":"0 3 * * *","timezone":"Asia/Seoul","handler":{"module":"route.js","export":"run"}}]
}`, `exports.run = function (run) {
  if (run.name !== "cleanup" || run.runKey.indexOf(run.jobId + ":") !== 0 ||
      run.occurrenceKey.indexOf(run.jobId + "-") !== 0 || run.scheduledAt !== "2026-09-10T06:00:00Z") throw new Error("job metadata");
  return {completed:true};
};`)
	options, err := (JavaScriptOptions{Directory: directory}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := prepareJavaScript(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	appOptions := Options{JobsEnabled: true}
	if err := installJavaScriptJobs(&appOptions, runtime); err == nil || !strings.Contains(err.Error(), "JobServiceSubjects") {
		t.Fatalf("missing service subject error = %v", err)
	}

	runtime.options.JobServiceSubjects = map[string]uuid.UUID{"cleanup": uuid.New()}
	if err := installJavaScriptJobs(&appOptions, runtime); err != nil {
		t.Fatal(err)
	}
	if len(appOptions.Jobs) != 1 || appOptions.Jobs[0].Timezone != "Asia/Seoul" {
		t.Fatalf("jobs = %#v", appOptions.Jobs)
	}
	jobID := uuid.New()
	if err := appOptions.Jobs[0].Handler(context.Background(), JobRun{JobID: jobID, Name: "cleanup", FenceGeneration: 7, ScheduledAt: time.Date(2026, 9, 10, 6, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
}

// A JavaScript job runs until the runtime's maximum timeout (bounded by the
// scheduler deadline), not the short default meant for routes and hooks, and
// timeoutMs can only shorten it.
func TestJavaScriptJobsUseTheMaximumTimeoutUnlessTheManifestShortensIt(t *testing.T) {
	directory := t.TempDir()
	writeJavaScriptFixture(t, directory, `{
 "format":"pgbase.scripts/v1",
 "jobs":[
  {"name":"slow","schedule":"@every 1h","handler":{"module":"route.js","export":"run"}},
  {"name":"bounded","schedule":"@every 1h","timeoutMs":100,"handler":{"module":"route.js","export":"run"}}
 ]
}`, `exports.run = function () {
  var end = Date.now() + 300;
  while (Date.now() < end) {}
  return {completed:true};
};`)
	options, err := (JavaScriptOptions{Directory: directory, DefaultTimeout: 50 * time.Millisecond, MaximumTimeout: 5 * time.Second}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := prepareJavaScript(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	runtime.options.JobServiceSubjects = map[string]uuid.UUID{"slow": uuid.New(), "bounded": uuid.New()}
	appOptions := Options{JobsEnabled: true}
	if err := installJavaScriptJobs(&appOptions, runtime); err != nil {
		t.Fatal(err)
	}
	if len(appOptions.Jobs) != 2 {
		t.Fatalf("jobs = %#v", appOptions.Jobs)
	}
	run := JobRun{JobID: uuid.New(), FenceGeneration: 1, ScheduledAt: time.Now()}
	run.Name = "slow"
	if err := appOptions.Jobs[0].Handler(context.Background(), run); err != nil {
		t.Fatalf("job past the default timeout: %v", err)
	}
	run.Name = "bounded"
	var failure *jsvm.Error
	if err := appOptions.Jobs[1].Handler(context.Background(), run); !errors.As(err, &failure) || failure.Code != jsvm.CodeTimeout {
		t.Fatalf("job past its timeoutMs = %v", err)
	}

	runtime.options.MaximumTimeout = 50 * time.Millisecond
	appOptions = Options{JobsEnabled: true}
	if err := installJavaScriptJobs(&appOptions, runtime); err == nil || !strings.Contains(err.Error(), "timeoutMs") {
		t.Fatalf("timeoutMs above the maximum timeout = %v", err)
	}
}
