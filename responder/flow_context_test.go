package responder

import (
	"context"
	"strings"
	"testing"
	"time"

	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	crypto_proto "www.velocidex.com/golang/velociraptor/crypto/proto"
)

// Closing a flow sends its last log messages and then its final
// status. The logs must arrive first, and must not be dropped when
// the flow's context is cancelled right after the status.
func TestCloseSendsLogsBeforeFinalStatus(t *testing.T) {
	config_obj := &config_proto.Config{}

	// The loss was a race, so try many times.
	for i := 0; i < 300; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		output := make(chan *crypto_proto.VeloMessage)

		flow_context := newFlowContext(ctx, config_obj, output,
			&crypto_proto.VeloMessage{SessionId: "F.TestClose"}, nil)
		flow_context.AddLogMessage(ctx, "INFO", "last words")

		go flow_context.Close()

		var logs string
	loop:
		for {
			select {
			case msg := <-output:
				if msg.LogMessage != nil {
					logs += msg.LogMessage.Jsonl
				}
				if msg.FlowStats != nil {
					break loop
				}

			case <-time.After(10 * time.Second):
				cancel()
				t.Fatalf("Run %d: no final status after Close()", i)
			}
		}
		cancel()

		if !strings.Contains(logs, "last words") {
			t.Fatalf("Run %d: the log message did not arrive before the final status", i)
		}
	}
}
