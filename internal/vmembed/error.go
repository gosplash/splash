package vmembed

import runtimevm "gosplash.dev/splash/internal/vm"

const OutputLimit = "SPLASH_VM_OUTPUT_LIMIT"

func ErrorCode(code runtimevm.ErrorCode) string {
	if code == runtimevm.OutputError {
		return OutputLimit
	}
	return string(code)
}
