package workflow

import (
	"errors"
	"fmt"
	"testing"
)

type codedErr struct {
	code int
	text string
}

func (e codedErr) Error() string   { return e.text }
func (e codedErr) StatusCode() int { return e.code }

type httpCodedErr struct {
	code int
	text string
}

func (e httpCodedErr) Error() string   { return e.text }
func (e httpCodedErr) HTTPStatus() int { return e.code }

func TestStatusErrorClassification(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantCode  int
		wantPerm  bool
		wantRated bool
	}{
		{name: "port 443 tls error", err: errors.New("pms send: dial tcp api.example.com:443: connection refused"), wantCode: 0},
		{name: "port 443 timeout", err: errors.New("Post \"https://api.example.com:443/v1\": i/o timeout"), wantCode: 0},
		{name: "typed status 400", err: codedErr{code: 400, text: "bad request"}, wantCode: 400, wantPerm: true},
		{name: "wrapped typed status 404", err: fmt.Errorf("send failed: %w", codedErr{code: 404, text: "not found"}), wantCode: 404, wantPerm: true},
		{name: "HTTPStatus 400", err: httpCodedErr{code: 400, text: "bad request"}, wantCode: 400, wantPerm: true},
		{name: "typed 408 timeout", err: codedErr{code: 408, text: "request timeout"}, wantCode: 408},
		{name: "typed 425 too early", err: codedErr{code: 425, text: "too early"}, wantCode: 425},
		{name: "typed 429 rate limit", err: codedErr{code: 429, text: "slow down"}, wantCode: 429, wantRated: true},
		{name: "HTTPStatus 429 rate limit", err: httpCodedErr{code: 429, text: "slow down"}, wantCode: 429, wantRated: true},
		{name: "typed 503 transient", err: codedErr{code: 503, text: "unavailable"}, wantCode: 503},
		{name: "anchored status 400", err: errors.New("pms send: status 400 bad request"), wantCode: 400, wantPerm: true},
		{name: "anchored status code 422", err: errors.New("pms send: status code 422 unprocessable entity"), wantCode: 422, wantPerm: true},
		{name: "anchored status 503", err: errors.New("pms send: status 503 service unavailable"), wantCode: 503},
		{name: "anchored status 408", err: errors.New("pms send: status 408 request timeout"), wantCode: 408},
		{name: "anchored status 425", err: errors.New("pms send: status 425 too early"), wantCode: 425},
		{name: "anchored status 429", err: errors.New("pms send: status 429 too many requests"), wantCode: 429, wantRated: true},
		{name: "leading HTTP status phrase", err: errors.New("400 bad request"), wantCode: 400, wantPerm: true},
		{name: "leading 429 phrase", err: errors.New("429 too many requests"), wantCode: 429, wantRated: true},
		{name: "unrelated 404 digits", err: errors.New("room 404 door"), wantCode: 0},
		{name: "sentinel permanent", err: ErrPermanentSend, wantPerm: true},
		{name: "sentinel rate limited", err: ErrRateLimited, wantPerm: false, wantRated: true},
		{name: "plain permanent text", err: errors.New("permanent failure"), wantPerm: true},
		{name: "plain network error", err: errors.New("connection reset by peer"), wantCode: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := statusCodeFromError(tc.err); got != tc.wantCode {
				t.Fatalf("statusCodeFromError(%v) = %d, want %d", tc.err, got, tc.wantCode)
			}
			if got := isPermanentSendError(tc.err); got != tc.wantPerm {
				t.Fatalf("isPermanentSendError(%v) = %v, want %v", tc.err, got, tc.wantPerm)
			}
			if got := isRateLimitedError(tc.err); got != tc.wantRated {
				t.Fatalf("isRateLimitedError(%v) = %v, want %v", tc.err, got, tc.wantRated)
			}
		})
	}
	if statusCodeFromError(nil) != 0 || isPermanentSendError(nil) || isRateLimitedError(nil) {
		t.Fatal("nil error misclassified")
	}
}
