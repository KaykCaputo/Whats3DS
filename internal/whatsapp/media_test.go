//go:build !wasip1

package whatsapp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type testRoundTripper struct{ response *http.Response }

func (t testRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return t.response, nil
}

type closeTracker struct {
	io.Reader
	closed bool
}

func (r *closeTracker) Close() error {
	r.closed = true
	return nil
}

func boundedRequest(limit int) *http.Request {
	request, _ := http.NewRequest(http.MethodGet, "https://media.whatsapp.net/file", nil)
	return request.WithContext(context.WithValue(request.Context(), mediaBudgetKey{}, limit))
}

func TestMediaBudgetTransportBoundsUnknownLengthAndClosesOversizedResponse(t *testing.T) {
	const budget = 32
	body := &closeTracker{Reader: strings.NewReader(strings.Repeat("x", budget+65))}
	transport := MediaBudgetTransport{Base: testRoundTripper{response: &http.Response{
		StatusCode: http.StatusOK, ContentLength: -1, Body: body,
	}}}
	response, err := transport.RoundTrip(boundedRequest(budget))
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err == nil {
		t.Fatal("read more than the media budget")
	}
	if !body.closed {
		t.Fatal("response body was not closed")
	}
}

func TestMediaBudgetTransportRejectsDeclaredOversize(t *testing.T) {
	body := &closeTracker{Reader: strings.NewReader("unused")}
	transport := MediaBudgetTransport{Base: testRoundTripper{response: &http.Response{
		StatusCode: http.StatusOK, ContentLength: 256, Body: body,
	}}}
	_, err := transport.RoundTrip(boundedRequest(32))
	if err == nil {
		t.Fatal("accepted declared media above budget")
	}
	if !body.closed {
		t.Fatal("oversized response body was not closed")
	}
}

func TestMediaBudgetTransportLeavesUnmarkedRequestsUnchanged(t *testing.T) {
	body := &closeTracker{Reader: strings.NewReader(strings.Repeat("x", 256))}
	transport := MediaBudgetTransport{Base: testRoundTripper{response: &http.Response{
		StatusCode: http.StatusOK, ContentLength: 256, Body: body,
	}}}
	request, _ := http.NewRequest(http.MethodGet, "https://web.whatsapp.com/", nil)
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if len(data) != 256 {
		t.Fatalf("read %d bytes from an unmarked response", len(data))
	}
}
