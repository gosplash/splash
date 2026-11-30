#ifndef SPLASH_VM_H
#define SPLASH_VM_H

#include <stdint.h>

#define SPLASH_VM_V1_MAX_CLOSED_ARTIFACT_BYTES (256 * 1024)

#ifdef __cplusplus
extern "C" {
#endif

/*
 * Splash closed VM C ABI v1. Handles are typed, process-local uint64_t
 * identifiers. Zero is invalid. Release every live handle once. A released
 * identifier is never reassigned by this library instance.
 *
 * The host supplies live, correctly aligned C memory for all pointer
 * arguments. Writable outputs must be disjoint from one another and from
 * the artifact span. The artifact must remain readable and unchanged
 * throughout load. The library owns a decoded snapshot on return.
 *
 * Supply an unused or disposed result to each call accepting a result.
 * The call initializes the struct. Non-null output, code and detail belong
 * to that result until splash_vm_v1_result_dispose. Preserve the returned
 * pointers and keep one owner for those allocations. The host must
 * synchronize access to shared C storage.
 * Buffers remain valid after all handles are released. Code and detail are
 * NUL-terminated UTF-8 strings. Code and counters describe a VM fault when
 * available. Output is a byte span, including complete writes preceding a
 * VM fault or observed cancellation.
 */
typedef uint64_t splash_vm_v1_handle;
typedef uint32_t splash_vm_v1_status;
typedef const uint8_t *splash_vm_v1_bytes;

enum {
    SPLASH_VM_V1_OK = 0,
    SPLASH_VM_V1_INVALID_ARGUMENT = 1,
    SPLASH_VM_V1_INVALID_ARTIFACT = 2,
    SPLASH_VM_V1_INVALID_LIMITS = 3,
    SPLASH_VM_V1_INVALID_HANDLE = 4,
    SPLASH_VM_V1_BUSY = 5,
    SPLASH_VM_V1_INVOCATION_USED = 6,
    SPLASH_VM_V1_CANCELED = 7,
    SPLASH_VM_V1_EXECUTION_FAULT = 8,
    SPLASH_VM_V1_HANDLE_EXHAUSTED = 9
};

typedef struct splash_vm_v1_limits {
    uint64_t instructions;
    uint64_t frames;
    uint64_t aggregate_slots;
    uint64_t output_bytes;
} splash_vm_v1_limits;

typedef struct splash_vm_v1_result {
    uint8_t *output;
    uint64_t output_len;
    char *code;
    char *detail;
    uint64_t instruction_count;
    uint64_t frame_depth;
} splash_vm_v1_result;

uint32_t splash_vm_v1_abi_version(void);
splash_vm_v1_status splash_vm_v1_default_limits(splash_vm_v1_limits *out);

/* data, out and result are required. The byte limit includes the frame header. */
splash_vm_v1_status splash_vm_v1_application_load(
    splash_vm_v1_bytes data, uint64_t size, splash_vm_v1_handle *out, splash_vm_v1_result *result);

/*
 * Zero grants zero units of that resource. Frames and output_bytes must fit
 * the host's signed machine integer. Instances own a snapshot and can outlive
 * their application handle. out and result are required.
 */
splash_vm_v1_status splash_vm_v1_instance_create(
    splash_vm_v1_handle application, splash_vm_v1_limits limits,
    splash_vm_v1_handle *out, splash_vm_v1_result *result);

/* A fresh invocation has no deadline. The required out receives its handle. */
splash_vm_v1_status splash_vm_v1_invocation_create(splash_vm_v1_handle *out);

/* Cancellation is cooperative and idempotent for a live invocation handle. */
splash_vm_v1_status splash_vm_v1_invocation_cancel(splash_vm_v1_handle invocation);

/*
 * An accepted run consumes its invocation, including pre-canceled runs.
 * Busy rejection preserves a fresh token. A run stays active through result
 * finalization. Different instances can run concurrently. result is required.
 */
splash_vm_v1_status splash_vm_v1_instance_run(
    splash_vm_v1_handle instance, splash_vm_v1_handle invocation, splash_vm_v1_result *result);

/*
 * Active instances and invocations return busy. An operation that already
 * looked up an application may complete after that application is released.
 */
splash_vm_v1_status splash_vm_v1_handle_release(splash_vm_v1_handle handle);

/* Disposes C storage and zeros an initialized result. NULL is accepted. */
void splash_vm_v1_result_dispose(splash_vm_v1_result *result);

#ifdef __cplusplus
}
#endif

#endif
