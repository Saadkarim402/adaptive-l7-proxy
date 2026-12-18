//go:build windows

package main

import "os"

func notifyReloadSignal(_ chan<- os.Signal) {}
