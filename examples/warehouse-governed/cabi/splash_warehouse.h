#ifndef SPLASH_WAREHOUSE_H
#define SPLASH_WAREHOUSE_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#define SPLASH_WAREHOUSE_V1_MAX_ENVELOPE_BYTES (1024 * 1024)
#define SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES 1024
#define SPLASH_WAREHOUSE_V1_MAX_SCOPE 32
#define SPLASH_WAREHOUSE_V1_DIGEST_SIZE 32
#define SPLASH_WAREHOUSE_V1_FAULT_CODE_SIZE 96

typedef uint32_t splash_warehouse_v1_status;

enum {
    SPLASH_WAREHOUSE_V1_OK = 0,
    SPLASH_WAREHOUSE_V1_INVALID_ARGUMENT = 1,
    SPLASH_WAREHOUSE_V1_INVALID_ARTIFACT = 2,
    SPLASH_WAREHOUSE_V1_INVALID_LIMITS = 3,
    SPLASH_WAREHOUSE_V1_EXECUTION_FAULT = 4
};

enum {
    SPLASH_WAREHOUSE_V1_ROLE_COMMIT = 1
};

enum {
    SPLASH_WAREHOUSE_V1_NO_DISPATCH = 0,
    SPLASH_WAREHOUSE_V1_COMMITTED = 1,
    SPLASH_WAREHOUSE_V1_REJECTED = 2,
    SPLASH_WAREHOUSE_V1_UNKNOWN = 3
};

enum {
    SPLASH_WAREHOUSE_V1_UNCONSUMED = 0,
    SPLASH_WAREHOUSE_V1_CONSUMED = 1,
    SPLASH_WAREHOUSE_V1_CONSUMPTION_UNKNOWN = 2
};

enum {
    SPLASH_WAREHOUSE_V1_NO_REJECTION = 0,
    SPLASH_WAREHOUSE_V1_INSUFFICIENT_STOCK = 1,
    SPLASH_WAREHOUSE_V1_QUANTITY_OVERFLOW = 2,
    SPLASH_WAREHOUSE_V1_RECEIPT_EXHAUSTED = 3
};

typedef struct {
    const uint8_t *data;
    uint64_t size;
} splash_warehouse_v1_span;

typedef struct {
    uint8_t bytes[SPLASH_WAREHOUSE_V1_DIGEST_SIZE];
} splash_warehouse_v1_digest;

typedef struct {
    int64_t sku;
    int64_t quantity;
} splash_warehouse_v1_line;

typedef struct {
    splash_warehouse_v1_line lines[2];
} splash_warehouse_v1_order;

typedef struct {
    int64_t skus[SPLASH_WAREHOUSE_V1_MAX_SCOPE];
    uint32_t count;
} splash_warehouse_v1_scope;

typedef struct {
    uint32_t role;
    splash_warehouse_v1_span principal;
    splash_warehouse_v1_span invocation;
    splash_warehouse_v1_scope scope;
} splash_warehouse_v1_grant;

typedef struct {
    uint32_t role;
    splash_warehouse_v1_digest receipt_digest;
    splash_warehouse_v1_digest artifact_digest;
} splash_warehouse_v1_target;

typedef struct {
    splash_warehouse_v1_span issuer;
    splash_warehouse_v1_span issuance_id;
    splash_warehouse_v1_target target;
    splash_warehouse_v1_order order;
    splash_warehouse_v1_span principal;
    splash_warehouse_v1_span invocation;
    splash_warehouse_v1_scope scope;
    int64_t expires_unix_seconds;
    uint32_t expires_nanoseconds;
} splash_warehouse_v1_issuance;

typedef struct {
    uint64_t instructions;
    uint64_t frames;
    uint64_t aggregate_slots;
    uint64_t output_bytes;
} splash_warehouse_v1_limits;

typedef struct {
    int64_t id;
    splash_warehouse_v1_order order;
} splash_warehouse_v1_receipt;

typedef struct {
    uint32_t state;
    uint32_t consumption;
    uint32_t rejection;
    splash_warehouse_v1_receipt receipt;
} splash_warehouse_v1_outcome;

typedef struct {
    splash_warehouse_v1_issuance issuance;
    splash_warehouse_v1_digest request_digest;
} splash_warehouse_v1_request;

typedef struct {
    splash_warehouse_v1_digest request_digest;
    splash_warehouse_v1_outcome outcome;
} splash_warehouse_v1_reply;

/*
 * This callback receives the checked inventory.reserve_batch version 1 request.
 * The request, all its spans, and the writable reply are borrowed for the
 * callback. Return zero for a reply with the exact request digest. Set receipt
 * only for commit and rejection only for a known business rejection. A nonzero
 * return supplies no durable facts. Reconcile an unknown outcome in the store
 * by the original issuer and issuance ID before any further attempt.
 */
typedef uint32_t (*splash_warehouse_v1_reserve)(
    void *context, const splash_warehouse_v1_request *request,
    splash_warehouse_v1_reply *reply);

typedef struct {
    splash_warehouse_v1_span envelope;
    splash_warehouse_v1_digest receipt_pin;
    splash_warehouse_v1_order order;
    splash_warehouse_v1_grant grant;
    splash_warehouse_v1_issuance issuance;
    splash_warehouse_v1_limits limits;
} splash_warehouse_v1_invocation;

typedef const splash_warehouse_v1_invocation *splash_warehouse_v1_input;

typedef struct {
    splash_warehouse_v1_outcome outcome;
    uint8_t fault_code[SPLASH_WAREHOUSE_V1_FAULT_CODE_SIZE];
} splash_warehouse_v1_result;

uint32_t splash_warehouse_v1_abi_version(void);
splash_warehouse_v1_status splash_warehouse_v1_default_limits(splash_warehouse_v1_limits *out);

/*
 * Invoke one profile-3 Warehouse order synchronously. The host independently
 * authenticates the exact envelope and raw receipt pin and supplies the
 * trusted grant and stored issuance. The store owns authorization, expiry,
 * transaction, consumption, and reconciliation at dispatch.
 *
 * Keep input and readable spans live and unchanged through return. The result
 * is caller-owned and must be writable and disjoint from input and callback
 * storage. The library initializes it and retains no pointer after return.
 * Exact digests are raw bytes. Identity spans are nonempty UTF-8. Scope counts
 * are 1 to 32. A zero limit grants zero units of that resource.
 *
 * The result reports durable disposition even when the status reports a VM
 * fault. fault_code is a NUL-terminated public VM code when available.
 * Each call instantiates its own runtime. The host manages timeout and store
 * concurrency for the synchronous callback.
 */
splash_warehouse_v1_status splash_warehouse_v1_commit(
    splash_warehouse_v1_input input, splash_warehouse_v1_reserve reserve,
    void *context, splash_warehouse_v1_result *result);

#ifdef __cplusplus
}
#endif

#endif
