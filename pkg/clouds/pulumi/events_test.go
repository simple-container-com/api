// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/pulumi/pulumi/sdk/v3/go/auto/events"
	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"

	"github.com/simple-container-com/api/pkg/api/logger"
)

type logLine struct {
	level string
	text  string
}

type recordingLogger struct {
	logger.Logger
	lines []logLine
}

func (l *recordingLogger) record(level, format string, a ...any) {
	l.lines = append(l.lines, logLine{level: level, text: fmt.Sprintf(format, a...)})
}

func (l *recordingLogger) Error(_ context.Context, format string, a ...any) {
	l.record("ERROR", format, a...)
}

func (l *recordingLogger) Warn(_ context.Context, format string, a ...any) {
	l.record("WARN", format, a...)
}

func (l *recordingLogger) Info(_ context.Context, format string, a ...any) {
	l.record("INFO", format, a...)
}

func (l *recordingLogger) Debug(_ context.Context, format string, a ...any) {
	l.record("DEBUG", format, a...)
}

func diagnosticEvent(urn, severity, message string) events.EngineEvent {
	return events.EngineEvent{EngineEvent: apitype.EngineEvent{
		DiagnosticEvent: &apitype.DiagnosticEvent{URN: urn, Severity: severity, Message: message},
	}}
}

func TestProcessEvent_WarningDiagnosticPrintedAtWarn(t *testing.T) {
	RegisterTestingT(t)

	log := &recordingLogger{}
	p := &pulumi{logger: log}
	ctx := WithContextAction(context.Background(), ActionContextDeploy)

	urn := "urn:pulumi:app--staging-ru::app::yandex:index/serverlessContainer:ServerlessContainer::app--staging-ru"
	msg := "Failed to deploy revision: rpc error: code = InvalidArgument desc = PORT is reserved\nsecond line of detail"
	p.processEvent(ctx, diagnosticEvent(urn, "warning", msg+"\n"))

	Expect(log.lines).To(HaveLen(1))
	Expect(log.lines[0].level).To(Equal("WARN"))
	Expect(log.lines[0].text).To(Equal("[deploy][pulumi/warning] " + urn + ": " + msg))
}

func TestProcessEvent_WarningDiagnosticPrintedInPreview(t *testing.T) {
	RegisterTestingT(t)

	log := &recordingLogger{}
	p := &pulumi{logger: log}
	ctx := WithContextAction(context.Background(), ActionContextPreview)

	p.processEvent(ctx, diagnosticEvent("urn:pulumi:s::p::t::n", "warning", "deprecated field"))

	Expect(log.lines).To(ConsistOf(logLine{level: "WARN", text: "[preview][pulumi/warning] urn:pulumi:s::p::t::n: deprecated field"}))
}

func TestProcessEvent_OtherDiagnosticsStayAtInfo(t *testing.T) {
	RegisterTestingT(t)

	log := &recordingLogger{}
	p := &pulumi{logger: log}
	ctx := WithContextAction(context.Background(), ActionContextDeploy)

	urn := "urn:pulumi:s::p::docker:index/image:Image::app"
	p.processEvent(ctx, diagnosticEvent(urn, "info", "#5 pushing layer"))

	Expect(log.lines).To(Equal([]logLine{
		{level: "INFO", text: "[deploy][pulumi/diagnostic] " + urn + ": #5 pushing layer"},
	}))
}

// A traced gRPC call carries whatever configuration it passed. The engine and
// the language SDKs emit those traces as debug diagnostics, so they go to DEBUG
// and print only when the operator asked for verbose output.
func TestProcessEvent_DebugDiagnosticPrintedAtDebug(t *testing.T) {
	RegisterTestingT(t)

	log := &recordingLogger{}
	p := &pulumi{logger: log}
	ctx := WithContextAction(context.Background(), ActionContextDeploy)

	urn := "urn:pulumi:s::p::pulumi:providers:aws::default"
	p.processEvent(ctx, diagnosticEvent(urn, "debug", "getResource Invoke RPC finished: err: null\n"))

	Expect(log.lines).To(Equal([]logLine{
		{level: "DEBUG", text: "[deploy][pulumi/debug] " + urn + ": getResource Invoke RPC finished: err: null"},
	}))
}

// captureStdout redirects os.Stdout for the lifetime of fn and returns what was
// written. The logger writes to stdout with fmt.Println rather than to a writer
// it is given, so printing it is the only way to see what an operator would.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w

	var buf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&buf, r)
	}()

	fn()
	_ = w.Close()
	wg.Wait()
	os.Stdout = orig

	return buf.String()
}

// End to end, through the logger an operator really runs with: a provider's
// credentials must not reach the output. The message is the shape a language
// SDK traces an invoke in, with AWS's own documented example key id and a
// made-up secret key.
func TestProcessEvent_ProviderCredentialsNeverPrinted(t *testing.T) {
	RegisterTestingT(t)

	const (
		keyID     = "AKIAIOSFODNN7EXAMPLE"
		secretKey = "wJalrXUtnFEMIfakeK7MDENGbPxRfiCYfakeKEY"
	)
	urn := "urn:pulumi:app--staging::app::pulumi:providers:aws::default_6_66_2"
	message := `getResource Invoke RPC finished: err: null, resp: {"region":"eu-central-1",` +
		`"accessKey":"` + keyID + `","secretKey":"` + secretKey + `"}` + "\n"

	real := logger.New()
	p := &pulumi{logger: real}
	base := WithContextAction(context.Background(), ActionContextDeploy)

	// Without verbose the trace is not printed at all.
	Expect(captureStdout(t, func() {
		p.processEvent(base, diagnosticEvent(urn, "debug", message))
	})).To(BeEmpty())

	// With verbose it is, without the credentials it carried.
	verbose := captureStdout(t, func() {
		p.processEvent(real.SetLogLevel(base, logger.LogLevelDebug), diagnosticEvent(urn, "debug", message))
	})
	Expect(verbose).To(ContainSubstring("getResource Invoke RPC finished"))
	Expect(verbose).To(ContainSubstring("eu-central-1"))
	Expect(verbose).ToNot(ContainSubstring(keyID))
	Expect(verbose).ToNot(ContainSubstring(secretKey))

	// The same for a severity that does print by default.
	info := captureStdout(t, func() {
		p.processEvent(base, diagnosticEvent(urn, "info", message))
	})
	Expect(info).To(ContainSubstring("getResource Invoke RPC finished"))
	Expect(info).ToNot(ContainSubstring(keyID))
	Expect(info).ToNot(ContainSubstring(secretKey))
}
