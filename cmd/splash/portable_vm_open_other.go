//go:build !unix

package main

// On Windows, CreateFile returns immediately if a named pipe has no available instance.
const portableVMReadFlags = 0
