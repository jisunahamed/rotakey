package app

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestKimiUpstreamWaitCancelsBeforeHeaders(t *testing.T) {
	client := &http.Client{Transport: businessTestTransport(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, finish, err := doBeforeUpstreamDeadline(client, req, time.Now().Add(10*time.Millisecond))
	defer finish()
	if response != nil || !errors.Is(err, errUpstreamQueueBudget) || req.Context().Err() != nil {
		t.Fatalf("wait should expire without cancelling the caller: response=%v err=%v", response, err)
	}
}

func TestKimiUpstreamWaitDoesNotCancelBodyAfterHeaders(t *testing.T) {
	var upstream *http.Request
	client := &http.Client{Transport: businessTestTransport(func(req *http.Request) (*http.Response, error) {
		upstream = req
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("completion"))}, nil
	})}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(100 * time.Millisecond)
	response, finish, err := doBeforeUpstreamDeadline(client, req, deadline)
	defer finish()
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	time.Sleep(time.Until(deadline) + 10*time.Millisecond)
	body, err := io.ReadAll(response.Body)
	if err != nil || upstream.Context().Err() != nil || string(body) != "completion" {
		t.Fatalf("body should still be readable after headers: body=%q err=%v context=%v", body, err, upstream.Context().Err())
	}
}
