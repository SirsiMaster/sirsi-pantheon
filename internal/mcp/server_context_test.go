package mcp

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestContextToolReceivesConnectionCancellation(t *testing.T) {
	server := NewBareServer("fixture", "1", "", "[fixture] ")
	started := make(chan struct{})
	server.RegisterContextTool(Tool{Name: "cancellable"}, func(ctx context.Context, _ map[string]interface{}) (*ToolResult, error) {
		close(started)
		<-ctx.Done()
		return textResult("canceled", true), nil
	})
	input, send := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(func() { _ = input.Close(); _ = send.Close() })
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- server.RunWithIOContext(ctx, input, &output) }()
	if _, err := io.WriteString(send, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cancellable","arguments":{}}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("connection cancellation did not reach tool handler")
	}
	if !strings.Contains(output.String(), "canceled") {
		t.Fatalf("missing handler response: %q", output.String())
	}
}
