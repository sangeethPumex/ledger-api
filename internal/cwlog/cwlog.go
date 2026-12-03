// Package cwlog ships the server's logs to one CloudWatch log group as JSON events:
// "log" (every log line), "request", "outbound", "postgres", "worker" and "runtime". Streams are weekly.
// Until Setup is given a group, every function here does nothing.
package cwlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
)

const (
	maxEvent   = 250_000 // bytes in one event
	batchBytes = 500_000 // send past this; with one more event it stays under the API's 1 MiB per call
	batchCount = 1000    // API limit is 10,000
	flushEvery = 5 * time.Second
	apiTimeout = 10 * time.Second
)

type api interface {
	PutLogEvents(context.Context, *cloudwatchlogs.PutLogEventsInput, ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.PutLogEventsOutput, error)
	CreateLogStream(context.Context, *cloudwatchlogs.CreateLogStreamInput, ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.CreateLogStreamOutput, error)
}

type entry struct {
	at  time.Time
	msg string
}

type shipper struct {
	api     api
	group   string
	in      chan entry
	flush   chan chan struct{}
	dropped atomic.Int64
}

// sink is set once by Setup, before any other goroutine starts.
var sink *shipper

// Setup turns shipping on when group is not empty. The AWS region and credentials come from the usual chain.
// Log lines keep going to stderr as before.
func Setup(ctx context.Context, group string) error {
	if group == "" {
		return nil
	}
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return err
	}
	if cfg.Region == "" {
		return errors.New("cwlog: set AWS_REGION")
	}
	sink = newShipper(cloudwatchlogs.NewFromConfig(cfg), group)
	go sink.run()
	log.SetOutput(io.MultiWriter(os.Stderr, lines{}))
	http.DefaultTransport = outbound{http.DefaultTransport}
	go sampleRuntime(time.Minute)
	return nil
}

func newShipper(a api, group string) *shipper {
	return &shipper{api: a, group: group, in: make(chan entry, 10_000), flush: make(chan chan struct{})}
}

// Flush sends what is waiting; call it before the process exits. It gives up after the API timeout.
func Flush() {
	if sink == nil {
		return
	}
	timeout := time.After(apiTimeout)
	done := make(chan struct{})
	select {
	case sink.flush <- done:
	case <-timeout:
		return
	}
	select {
	case <-done:
	case <-timeout:
	}
}

type userKey struct{}

// WithUser labels the events made under ctx with a person's name.
func WithUser(ctx context.Context, user string) context.Context {
	return context.WithValue(ctx, userKey{}, user)
}

func userOf(ctx context.Context) string {
	u, _ := ctx.Value(userKey{}).(string)
	return u
}

// emit queues one event. It never blocks the caller.
func emit(kind, user string, fields map[string]any) {
	s := sink
	if s == nil {
		return
	}
	now := time.Now()
	fields["type"], fields["time"] = kind, now.UTC().Format(time.RFC3339Nano)
	if user != "" {
		fields["user"] = user
	}
	b, err := json.Marshal(fields)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cwlog: %s event: %v\n", kind, err)
		return
	}
	msg := string(b)
	if len(msg) > maxEvent {
		msg = strings.ToValidUTF8(msg[:maxEvent], "")
	}
	select {
	case s.in <- entry{now, msg}:
	default:
		s.dropped.Add(1)
	}
}

// lines turns the standard logger's output into "log" events.
type lines struct{}

func (lines) Write(p []byte) (int, error) {
	emit("log", "", map[string]any{"msg": strings.TrimRight(string(p), "\n")})
	return len(p), nil
}

func (s *shipper) run() {
	tick := time.NewTicker(flushEvery)
	var batch []entry
	size := 0
	send := func() {
		if n := s.dropped.Swap(0); n > 0 {
			fmt.Fprintf(os.Stderr, "cwlog: queue full, dropped %d events\n", n)
		}
		s.send(batch)
		batch, size = nil, 0
	}
	add := func(e entry) {
		batch = append(batch, e)
		size += len(e.msg) + 26 // the API counts 26 bytes of overhead per event
		if size >= batchBytes || len(batch) >= batchCount {
			send()
		}
	}
	for {
		select {
		case e := <-s.in:
			add(e)
		case <-tick.C:
			send()
		case done := <-s.flush:
			for n := len(s.in); n > 0; n-- {
				add(<-s.in)
			}
			send()
			close(done)
		}
	}
}

// stream is the weekly stream an event belongs to, e.g. backend-2026-W49 (ISO week, UTC).
func stream(t time.Time) string {
	y, w := t.UTC().ISOWeek()
	return fmt.Sprintf("backend-%d-W%02d", y, w)
}

func (s *shipper) send(batch []entry) {
	// The API wants each call in time order, and concurrent callers can queue slightly out of order.
	slices.SortStableFunc(batch, func(a, b entry) int { return a.at.Compare(b.at) })
	for len(batch) > 0 {
		name, n := stream(batch[0].at), 1
		for n < len(batch) && stream(batch[n].at) == name {
			n++
		}
		// ponytail: a batch that still fails after the SDK's retries is dropped from CloudWatch ("log" lines stay on stderr); spool to disk if that matters.
		if err := s.put(name, batch[:n]); err != nil {
			fmt.Fprintf(os.Stderr, "cwlog: dropped %d events: %v\n", n, err)
		}
		batch = batch[n:]
	}
}

// put writes to a stream, creating it the first time (a new week, or someone deleted it).
func (s *shipper) put(name string, batch []entry) error {
	ctx, cancel := context.WithTimeout(context.Background(), apiTimeout)
	defer cancel()
	in := &cloudwatchlogs.PutLogEventsInput{LogGroupName: aws.String(s.group), LogStreamName: aws.String(name)}
	for _, e := range batch {
		in.LogEvents = append(in.LogEvents, types.InputLogEvent{Timestamp: aws.Int64(e.at.UnixMilli()), Message: aws.String(e.msg)})
	}
	_, err := s.api.PutLogEvents(ctx, in)
	var missing *types.ResourceNotFoundException
	if !errors.As(err, &missing) {
		return err
	}
	_, err = s.api.CreateLogStream(ctx, &cloudwatchlogs.CreateLogStreamInput{LogGroupName: in.LogGroupName, LogStreamName: in.LogStreamName})
	var exists *types.ResourceAlreadyExistsException
	if err != nil && !errors.As(err, &exists) {
		return fmt.Errorf("create stream %s in group %s: %w", name, s.group, err)
	}
	_, err = s.api.PutLogEvents(ctx, in)
	return err
}
