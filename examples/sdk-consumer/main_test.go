package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestPublishedSDK(t *testing.T) {
	var output bytes.Buffer
	if err := render(context.Background(), example, &output); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(output.Bytes(), []byte("fixture-secret")) {
		t.Fatal("redacted output contains an environment secret")
	}
	var got struct {
		Diff struct {
			Changed []struct{ Path string }
		}
	}
	if err := json.Unmarshal(output.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, change := range got.Diff.Changed {
		if change.Path == "config.image" {
			return
		}
	}
	t.Fatal("missing image change in inspect comparison")
}
