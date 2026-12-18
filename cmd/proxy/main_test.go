package main

import "testing"

func TestRunMissingConfig(t *testing.T) {
	if err := run("nonexistent-config.yaml"); err == nil {
		t.Fatal("expected error for missing config file")
	}
}
