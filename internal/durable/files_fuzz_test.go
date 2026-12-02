package durable

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func FuzzDurableRecord(f *testing.F) {
	if !Supported {
		f.Skip("local recovery is unavailable")
	}
	for _, seed := range []string{
		`{}`, `null`, `{"Key":{"RunID":"run"},"Result":null}`, `{"Unexpected":true}`,
		`{"Result":{"Completion":{"Content":"中文"}}}`, `{"Result":`, `{} {}`, "{}\x00", "\xff",
	} {
		f.Add([]byte(seed), uint8(0), uint32(0), false)
	}
	f.Add([]byte("completed"), uint8(1), uint32(1), true)
	f.Add([]byte("pending"), uint8(2), uint32(2), false)
	f.Add([]byte("unknown field"), uint8(3), uint32(3), true)
	f.Add([]byte("nested unknown field"), uint8(4), uint32(4), false)
	key := contract.ReceiptKey{Runner: "runner", Subject: "subject", RunID: "run", CallID: "call", Tool: "search", Fingerprint: "original"}
	tool := &ReceiptTool{Directory: f.TempDir()}
	path := tool.path(key)
	f.Fuzz(func(t *testing.T, data []byte, corruption uint8, cut uint32, complete bool) {
		if len(data) > 8<<10 {
			t.Skip()
		}
		// Raw bytes model a damaged on-disk record. Successful reads must contain
		// exactly one complete JSON value, and preserve its decoded fields.
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		var decoded receiptRecord
		if err := Read(path, &decoded); err == nil {
			var expected receiptRecord
			if !json.Valid(data) || json.Unmarshal(data, &expected) != nil || !reflect.DeepEqual(decoded, expected) {
				t.Fatal("accepted incomplete JSON or changed decoded record")
			}
		}

		// The generated current-format receipt also guarantees useful valid
		// coverage when mutations of the raw input are mostly malformed JSON.
		record := receiptRecord{Key: key, Write: &contract.WriteIntent{Key: key}}
		if complete {
			record.Result = &contract.ToolResult{
				RunID: key.RunID, CallID: key.CallID, State: contract.ToolExecutionKnown,
				Completion: &contract.ToolCompletion{Outcome: contract.ToolSucceeded,
					Content: string(bytes.ToValidUTF8(data, []byte("\ufffd")))},
			}
		}
		if renamed, err := Write(path, record); err != nil || !renamed {
			t.Fatalf("write: renamed=%v, err=%v", renamed, err)
		}
		var restored receiptRecord
		if err := Read(path, &restored); err != nil || !reflect.DeepEqual(record, restored) {
			t.Fatalf("record did not round trip: %v", err)
		}
		receipt, intent, err := tool.LookupReceipt(context.Background(), key)
		if err != nil || (complete && (receipt == nil || !reflect.DeepEqual(receipt.Result, *record.Result) || intent != nil)) ||
			(!complete && (receipt != nil || !reflect.DeepEqual(intent, record.Write))) {
			t.Fatalf("pending/completed recovery changed: receipt=%v, intent=%v, err=%v", receipt, intent, err)
		}
		wrong := key
		wrong.Fingerprint = "other"
		if receipt, intent, err := tool.LookupReceipt(context.Background(), wrong); !errors.Is(err, contract.ErrAccessDenied) || receipt != nil || intent != nil {
			t.Fatal("recovered a receipt under a different fingerprint")
		}

		encoded, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		switch corruption % 5 {
		case 0:
			encoded = encoded[:int(cut%uint32(len(encoded)))]
		case 1:
			encoded = append(encoded, []byte("\n{}")...)
		case 2:
			encoded = append(encoded, 0xff)
		case 3:
			encoded = append(encoded[:len(encoded)-1], []byte(`,"Unexpected":true}`)...)
		case 4:
			encoded = bytes.Replace(encoded, []byte(`"Key":{`), []byte(`"Key":{"Unexpected":true,`), 1)
		}
		if err := os.WriteFile(path, encoded, 0600); err != nil {
			t.Fatal(err)
		}
		if err := Read(path, new(receiptRecord)); err == nil {
			t.Fatal("accepted a truncated record, unknown field, or invalid suffix")
		}
		if receipt, intent, err := tool.LookupReceipt(context.Background(), key); err == nil || receipt != nil || intent != nil {
			t.Fatal("recovery accepted a damaged receipt")
		}
	})
}

// Exercise the real 32 MiB boundary once, rather than allocating it per fuzz case.
func TestDurableRecordSizeLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "record")
	tooLarge := bytes.Repeat([]byte(" "), MaxRecordBytes+1)
	copy(tooLarge, "{}")
	if err := os.WriteFile(path, tooLarge, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Read(path, new(receiptRecord)); !errors.Is(err, errRecordLimit) {
		t.Fatalf("oversized read: %v", err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if renamed, err := WriteBytes(path, tooLarge); renamed || !errors.Is(err, errRecordLimit) {
		t.Fatalf("oversized write: renamed=%v, err=%v", renamed, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{}" {
		t.Fatalf("oversized write changed the previous commit: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("oversized write left temporary files: entries=%d, err=%v", len(entries), err)
	}
}
