package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	agent "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/examples/internal/demo"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = demo.WithCaller(ctx, demo.Subject)
	model := demo.ModelFunc(func(ctx context.Context, _ agent.ModelRequest) (agent.ModelStream, error) {
		return demo.Reply(ctx, agent.ModelReply{Finish: agent.ModelFinishStop, Text: "Hello, SuperAgent!"},
			"Hello", ", ", "SuperAgent!"), nil
	})
	client, err := demo.Client(demo.Config(model))
	if err != nil {
		return err
	}
	run, err := client.Start(ctx, agent.StartRequest{
		ID: "streaming-demo", Model: "offline", Input: agent.UserMessage{Text: "Say hello."},
	})
	if err != nil {
		return err
	}
	stream, err := run.Observe(ctx)
	if err != nil {
		return err
	}
	defer stream.Close() // Ends observation; Cancel is the separate Run operation.
	var draft strings.Builder
	var deltas int
	for {
		event, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if event.Kind == agent.EventTextDelta {
			deltas++
			draft.WriteString(event.TextDelta)
			fmt.Printf("delta: %q\n", event.TextDelta)
		}
	}
	result, err := run.Wait(ctx) // The complete result, rather than the display draft.
	if err != nil {
		return err
	}
	if result.Outcome != agent.Succeeded || result.Answer == nil ||
		result.Answer.Text != "Hello, SuperAgent!" || draft.String() != result.Answer.Text || deltas != 3 {
		return fmt.Errorf("unexpected streaming result: %+v", result)
	}
	fmt.Printf("Wait: %s answer=%q deltas=%d\n", result.Outcome, result.Answer.Text, deltas)
	return nil
}
