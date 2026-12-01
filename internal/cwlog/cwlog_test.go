package cwlog

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
)

// fake is a log group that starts with no streams.
type fake struct{ streams map[string][]string }

func (f *fake) PutLogEvents(_ context.Context, in *cloudwatchlogs.PutLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.PutLogEventsOutput, error) {
	got, ok := f.streams[*in.LogStreamName]
	if !ok {
		return nil, &types.ResourceNotFoundException{}
	}
	for _, e := range in.LogEvents {
		got = append(got, *e.Message)
	}
	f.streams[*in.LogStreamName] = got
	return &cloudwatchlogs.PutLogEventsOutput{}, nil
}

func (f *fake) CreateLogStream(_ context.Context, in *cloudwatchlogs.CreateLogStreamInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.CreateLogStreamOutput, error) {
	f.streams[*in.LogStreamName] = []string{}
	return &cloudwatchlogs.CreateLogStreamOutput{}, nil
}

func TestSendSplitsByWeekInTimeOrder(t *testing.T) {
	f := &fake{map[string][]string{}}
	sunday := time.Date(2026, 12, 6, 23, 59, 0, 0, time.UTC)
	newShipper(f, "g").send([]entry{{sunday.Add(time.Hour), "c"}, {sunday, "b"}, {sunday.Add(-time.Hour), "a"}})
	if got := strings.Join(f.streams["backend-2026-W49"], ""); got != "ab" {
		t.Errorf("week 49 = %q, want ab", got)
	}
	if got := strings.Join(f.streams["backend-2026-W50"], ""); got != "c" {
		t.Errorf("week 50 = %q, want c", got)
	}
}

func TestRequestsLogsReplyAndHidesSecrets(t *testing.T) {
	sink = newShipper(nil, "g") // not running: events stay in the queue
	defer func() { sink = nil }()
	sent := `{"endpoint":"https://push/abc","keys":{"auth":"s3cret","p256dh":"k\"ey"},"amount":5}`
	h := Requests(Tag("me", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, _ := io.ReadAll(r.Body); string(b) != sent {
			t.Errorf("handler read %q", b)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, strings.Repeat("x", maxBody+10))
	})))
	req := httptest.NewRequest("POST", "/jogger?a=1", strings.NewReader(sent))
	req.Header.Set("X-API-Key", "topsecret")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 201 || w.Body.Len() != maxBody+10 {
		t.Fatalf("client got %d with %d bytes", w.Code, w.Body.Len())
	}
	msg := (<-sink.in).msg
	for _, s := range []string{"topsecret", "s3cret", "push/abc", `k\\\"ey`} {
		if strings.Contains(msg, s) {
			t.Errorf("secret %q logged: %s", s, msg[:500])
		}
	}
	var e map[string]any
	if err := json.Unmarshal([]byte(msg), &e); err != nil {
		t.Fatal(err)
	}
	if e["user"] != "me" || e["status"] != 201.0 || e["panic"] != false || e["query"] != "a=1" || !strings.Contains(e["request_body"].(string), `"amount":5`) {
		t.Errorf("event %v %v %v %v %v", e["user"], e["status"], e["panic"], e["query"], e["request_body"])
	}
	if len(e["response_body"].(string)) != maxBody || e["response_bytes"] != float64(maxBody+10) {
		t.Errorf("response logged %d bytes of %v", len(e["response_body"].(string)), e["response_bytes"])
	}
}

func TestRuntimeMetricsEncode(t *testing.T) {
	m := runtimeMetrics()
	for _, k := range []string{"/sched/goroutines:goroutines", "/sched/threads/total:threads", "/memory/classes/heap/objects:bytes", "/gc/cycles/total:gc-cycles"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %s", k)
		}
	}
	if _, err := json.Marshal(m); err != nil {
		t.Fatal(err)
	}
}

// A log line has to reach the group by the time Flush returns, or the message before an exit is lost.
func TestFlushSendsQueuedEvents(t *testing.T) {
	f := &fake{map[string][]string{}}
	sink = newShipper(f, "g")
	defer func() { sink = nil }()
	go sink.run()
	if _, err := (lines{}).Write([]byte("going down\n")); err != nil {
		t.Fatal(err)
	}
	Flush()
	got := f.streams[stream(time.Now())]
	if len(got) != 1 || !strings.Contains(got[0], `"msg":"going down"`) {
		t.Errorf("sent %q", got)
	}
}
