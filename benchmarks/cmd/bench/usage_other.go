//go:build !linux

package main

import "os"

func resources(*sample, *os.ProcessState) {}
