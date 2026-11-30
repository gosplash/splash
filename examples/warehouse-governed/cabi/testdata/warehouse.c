#include "splash_warehouse.h"

#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef NDEBUG
#error "Warehouse C conformance requires assertions"
#endif

static const splash_warehouse_v1_order order = {.lines = {{2307, 3}, {1412, 4}}};
static const char principal[] = "warehouse-operator";
static const char invocation[] = "commit-order-1";
static const char issuer[] = "warehouse-supervisor";
static const char issuance_id[] = "order-1";
static const char denied[] = "SPLASH_VM_HOST_OPERATION_DENIED";
static const char unavailable[] = "SPLASH_VM_HOST_UNAVAILABLE";

static splash_warehouse_v1_span text_span(const char *text) {
    return (splash_warehouse_v1_span){.data = (const uint8_t *)text, .size = strlen(text)};
}

static splash_warehouse_v1_span read_envelope(const char *path) {
    FILE *file = fopen(path, "rb");
    assert(file != NULL);
    uint8_t *bytes = malloc(SPLASH_WAREHOUSE_V1_MAX_ENVELOPE_BYTES + 1);
    assert(bytes != NULL);
    size_t size = fread(bytes, 1, SPLASH_WAREHOUSE_V1_MAX_ENVELOPE_BYTES + 1, file);
    assert(size > 0 && size <= SPLASH_WAREHOUSE_V1_MAX_ENVELOPE_BYTES && feof(file) && !ferror(file));
    assert(fclose(file) == 0);
    return (splash_warehouse_v1_span){.data = bytes, .size = size};
}

static uint8_t hex_digit(char digit) {
    if (digit >= '0' && digit <= '9') {
        return (uint8_t)(digit - '0');
    }
    if (digit >= 'A' && digit <= 'F') {
        return (uint8_t)(digit - 'A' + 10);
    }
    assert(digit >= 'a' && digit <= 'f');
    return (uint8_t)(digit - 'a' + 10);
}

static splash_warehouse_v1_digest parse_digest(const char *hex) {
    splash_warehouse_v1_digest digest;
    assert(strlen(hex) == 2 * sizeof(digest.bytes));
    for (size_t i = 0; i < sizeof(digest.bytes); i++) {
        digest.bytes[i] = (uint8_t)((hex_digit(hex[2 * i]) << 4) | hex_digit(hex[2 * i + 1]));
    }
    return digest;
}

static void assert_span(splash_warehouse_v1_span actual, const char *expected) {
    assert(actual.size == strlen(expected) && actual.data != NULL);
    assert(memcmp(actual.data, expected, (size_t)actual.size) == 0);
}

static void assert_order(splash_warehouse_v1_order actual, splash_warehouse_v1_order expected) {
    for (size_t i = 0; i < 2; i++) {
        assert(actual.lines[i].sku == expected.lines[i].sku);
        assert(actual.lines[i].quantity == expected.lines[i].quantity);
    }
}

typedef enum {
    ACCEPT_ONCE,
    REJECT_STOCK,
    WRONG_ECHO,
    MISSING_REPLY,
    UNKNOWN_CONSUMED
} store_behavior;

typedef struct {
    splash_warehouse_v1_target target;
    splash_warehouse_v1_digest digest;
    store_behavior behavior;
    unsigned calls;
} simulated_store;

static uint32_t reserve(void *context, const splash_warehouse_v1_request *request,
                        splash_warehouse_v1_reply *reply) {
    assert(context != NULL && request != NULL && reply != NULL);
    simulated_store *store = context;
    const splash_warehouse_v1_issuance *issued = &request->issuance;
    assert_span(issued->issuer, issuer);
    assert_span(issued->issuance_id, issuance_id);
    assert_span(issued->principal, principal);
    assert_span(issued->invocation, invocation);
    assert(issued->target.role == SPLASH_WAREHOUSE_V1_ROLE_COMMIT);
    assert(memcmp(issued->target.receipt_digest.bytes, store->target.receipt_digest.bytes,
                  sizeof(issued->target.receipt_digest.bytes)) == 0);
    assert(memcmp(issued->target.artifact_digest.bytes, store->target.artifact_digest.bytes,
                  sizeof(issued->target.artifact_digest.bytes)) == 0);
    assert_order(issued->order, order);
    assert(issued->scope.count == 2 && issued->scope.skus[0] == 1412 && issued->scope.skus[1] == 2307);
    assert(issued->expires_unix_seconds == INT64_C(2000000000) && issued->expires_nanoseconds == 0);
    // The independently computed digest includes the fixed inventory.reserve_batch v1 operation.
    assert(memcmp(request->request_digest.bytes, store->digest.bytes, sizeof(store->digest.bytes)) == 0);

    store->calls++;
    *reply = (splash_warehouse_v1_reply){.request_digest = store->digest};
    switch (store->behavior) {
        case ACCEPT_ONCE:
            if (store->calls == 1) {
                reply->outcome = (splash_warehouse_v1_outcome){
                    .state = SPLASH_WAREHOUSE_V1_COMMITTED,
                    .consumption = SPLASH_WAREHOUSE_V1_CONSUMED,
                    .receipt = {.id = 1, .order = order},
                };
            }
            return 0;
        case REJECT_STOCK:
            reply->outcome = (splash_warehouse_v1_outcome){
                .state = SPLASH_WAREHOUSE_V1_REJECTED,
                .consumption = SPLASH_WAREHOUSE_V1_CONSUMED,
                .rejection = SPLASH_WAREHOUSE_V1_INSUFFICIENT_STOCK,
            };
            return 0;
        case WRONG_ECHO:
        case MISSING_REPLY:
            // A claimed commit supplies no durable facts when correlation or transport fails.
            reply->outcome = (splash_warehouse_v1_outcome){
                .state = SPLASH_WAREHOUSE_V1_COMMITTED,
                .consumption = SPLASH_WAREHOUSE_V1_CONSUMED,
                .receipt = {.id = 1, .order = order},
            };
            if (store->behavior == WRONG_ECHO) {
                reply->request_digest.bytes[0] ^= 1;
                return 0;
            }
            return 1;
        case UNKNOWN_CONSUMED:
            reply->outcome = (splash_warehouse_v1_outcome){
                .state = SPLASH_WAREHOUSE_V1_UNKNOWN,
                .consumption = SPLASH_WAREHOUSE_V1_CONSUMED,
            };
            return 0;
    }
    abort();
}

typedef struct {
    splash_warehouse_v1_status status;
    unsigned calls;
    uint32_t state;
    uint32_t consumption;
    uint32_t rejection;
    int64_t receipt_id;
    const char *fault;
} expected_result;

static void expect_commit(splash_warehouse_v1_input input, simulated_store *store, expected_result expected) {
    unsigned before = store->calls;
    splash_warehouse_v1_result result;
    memset(&result, 0xa5, sizeof(result));
    assert(splash_warehouse_v1_commit(input, reserve, store, &result) == expected.status);
    assert(store->calls == before + expected.calls);
    assert(result.outcome.state == expected.state);
    assert(result.outcome.consumption == expected.consumption);
    assert(result.outcome.rejection == expected.rejection);
    assert(result.outcome.receipt.id == expected.receipt_id);
    assert_order(result.outcome.receipt.order, expected.receipt_id ? order : (splash_warehouse_v1_order){0});
    const char *fault = expected.fault == NULL ? "" : expected.fault;
    assert(strlen(fault) < sizeof(result.fault_code));
    assert(memcmp(result.fault_code, fault, strlen(fault) + 1) == 0);
}

static void test_refused_invocations(splash_warehouse_v1_invocation valid, simulated_store *store) {
    const expected_result invalid_argument = {.status = SPLASH_WAREHOUSE_V1_INVALID_ARGUMENT};
    const expected_result invalid_artifact = {.status = SPLASH_WAREHOUSE_V1_INVALID_ARTIFACT};
    const expected_result invalid_limits = {.status = SPLASH_WAREHOUSE_V1_INVALID_LIMITS};
    const expected_result no_dispatch = {.status = SPLASH_WAREHOUSE_V1_EXECUTION_FAULT, .fault = denied};

    expect_commit(NULL, store, invalid_argument);

    splash_warehouse_v1_invocation input = valid;
    input.envelope = text_span("{}");
    expect_commit(&input, store, invalid_artifact);

    input = valid;
    input.receipt_pin.bytes[0] ^= 1;
    expect_commit(&input, store, invalid_artifact);

    input = valid;
    input.issuance.target.artifact_digest.bytes[0] ^= 1;
    expect_commit(&input, store, no_dispatch);

    input = valid;
    input.grant.principal = text_span("different-operator");
    expect_commit(&input, store, no_dispatch);

    input = valid;
    input.grant.scope.count = 1;
    expect_commit(&input, store, no_dispatch);

    input = valid;
    input.order.lines[0] = order.lines[1];
    input.order.lines[1] = order.lines[0];
    expect_commit(&input, store, no_dispatch);

    input = valid;
    input.limits.frames = UINT64_MAX;
    expect_commit(&input, store, invalid_limits);

    input = valid;
    input.limits.frames = 0;
    expect_commit(&input, store, (expected_result){
        .status = SPLASH_WAREHOUSE_V1_EXECUTION_FAULT, .fault = "SPLASH_VM_FRAME_LIMIT",
    });
}

static void test_store_outcomes(splash_warehouse_v1_invocation input, simulated_store *store) {
    const expected_result committed = {
        .status = SPLASH_WAREHOUSE_V1_OK,
        .calls = 1,
        .state = SPLASH_WAREHOUSE_V1_COMMITTED,
        .consumption = SPLASH_WAREHOUSE_V1_CONSUMED,
        .receipt_id = 1,
    };
    expect_commit(&input, store, committed);
    expect_commit(&input, store, (expected_result){
        .status = SPLASH_WAREHOUSE_V1_EXECUTION_FAULT, .calls = 1, .fault = denied,
    });

    store->behavior = REJECT_STOCK;
    expect_commit(&input, store, (expected_result){
        .status = SPLASH_WAREHOUSE_V1_OK,
        .calls = 1,
        .state = SPLASH_WAREHOUSE_V1_REJECTED,
        .consumption = SPLASH_WAREHOUSE_V1_CONSUMED,
        .rejection = SPLASH_WAREHOUSE_V1_INSUFFICIENT_STOCK,
    });

    expected_result unknown = {
        .status = SPLASH_WAREHOUSE_V1_EXECUTION_FAULT,
        .calls = 1,
        .state = SPLASH_WAREHOUSE_V1_UNKNOWN,
        .consumption = SPLASH_WAREHOUSE_V1_CONSUMPTION_UNKNOWN,
        .fault = "SPLASH_VM_HOST_INVALID_RESPONSE",
    };
    store->behavior = WRONG_ECHO;
    expect_commit(&input, store, unknown);

    store->behavior = MISSING_REPLY;
    unknown.fault = unavailable;
    expect_commit(&input, store, unknown);

    store->behavior = UNKNOWN_CONSUMED;
    unknown.consumption = SPLASH_WAREHOUSE_V1_CONSUMED;
    expect_commit(&input, store, unknown);

    // This literal report ends with the receipt line printed after the commit.
    static const char transcript[] =
        "warehouse-governed-v1\nwest\n2307\n3\n230\neast\n1412\n4\n875\nquote\n4190\n0\n1200\n304\n5694\ncommitted\n1\n";
    store->behavior = ACCEPT_ONCE;
    store->calls = 0;
    input.limits.output_bytes = sizeof(transcript) - 2;
    expected_result committed_with_fault = committed;
    committed_with_fault.status = SPLASH_WAREHOUSE_V1_EXECUTION_FAULT;
    committed_with_fault.fault = "SPLASH_VM_OUTPUT_LIMIT";
    expect_commit(&input, store, committed_with_fault);
}

int main(int argc, char **argv) {
    assert(argc == 5);
    assert(splash_warehouse_v1_abi_version() == 1);
    assert(splash_warehouse_v1_default_limits(NULL) == SPLASH_WAREHOUSE_V1_INVALID_ARGUMENT);
    splash_warehouse_v1_span envelope = read_envelope(argv[1]);
    splash_warehouse_v1_digest receipt = parse_digest(argv[2]);
    simulated_store store = {
        .target = {.role = SPLASH_WAREHOUSE_V1_ROLE_COMMIT, .receipt_digest = receipt,
                   .artifact_digest = parse_digest(argv[3])},
        .digest = parse_digest(argv[4]),
        .behavior = ACCEPT_ONCE,
    };
    static const char grant_principal[] = "warehouse-operator (unread grant bytes)";
    static const char issued_principal[] = "warehouse-operator (unread issuance bytes)";
    splash_warehouse_v1_invocation input = {
        .envelope = envelope,
        .receipt_pin = receipt,
        .order = order,
        .grant = {.role = SPLASH_WAREHOUSE_V1_ROLE_COMMIT,
                  .principal = {.data = (const uint8_t *)grant_principal, .size = sizeof(principal) - 1},
                  .invocation = text_span(invocation), .scope = {.skus = {2307, 1412}, .count = 2}},
        .issuance = {.issuer = text_span(issuer), .issuance_id = text_span(issuance_id), .target = store.target,
                     .order = order,
                     .principal = {.data = (const uint8_t *)issued_principal, .size = sizeof(principal) - 1},
                     .invocation = text_span(invocation), .scope = {.skus = {1412, 2307}, .count = 2},
                     .expires_unix_seconds = INT64_C(2000000000)},
    };
    assert(splash_warehouse_v1_default_limits(&input.limits) == SPLASH_WAREHOUSE_V1_OK);
    assert(input.limits.instructions == 1000000 && input.limits.frames == 256);
    assert(input.limits.aggregate_slots == 1000000 && input.limits.output_bytes == 128 * 1024);

    test_refused_invocations(input, &store);
    test_store_outcomes(input, &store);
    free((void *)envelope.data);
    puts("Warehouse C ABI conformance passed with a simulated store");
    return 0;
}
