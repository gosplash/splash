//go:build unix

package main

import "syscall"

// Opening a replaced path must let the caller inspect the handle even for a FIFO without a writer.
const portableVMReadFlags = syscall.O_NONBLOCK
