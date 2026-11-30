#include "splash_warehouse.h"

#include <stddef.h>
#include <stdio.h>

#define PRINT_TYPE(type) \
    printf(#type " %zu %zu\n", sizeof(splash_warehouse_v1_##type), _Alignof(splash_warehouse_v1_##type))
#define PRINT_FIELD(type, field) \
    printf(#type "." #field " %zu\n", offsetof(splash_warehouse_v1_##type, field))

int main(void) {
    PRINT_TYPE(span);
    PRINT_FIELD(span, data);
    PRINT_FIELD(span, size);

    PRINT_TYPE(digest);
    PRINT_FIELD(digest, bytes);

    PRINT_TYPE(line);
    PRINT_FIELD(line, sku);
    PRINT_FIELD(line, quantity);

    PRINT_TYPE(order);
    PRINT_FIELD(order, lines);

    PRINT_TYPE(scope);
    PRINT_FIELD(scope, skus);
    PRINT_FIELD(scope, count);

    PRINT_TYPE(grant);
    PRINT_FIELD(grant, role);
    PRINT_FIELD(grant, principal);
    PRINT_FIELD(grant, invocation);
    PRINT_FIELD(grant, scope);

    PRINT_TYPE(target);
    PRINT_FIELD(target, role);
    PRINT_FIELD(target, receipt_digest);
    PRINT_FIELD(target, artifact_digest);

    PRINT_TYPE(issuance);
    PRINT_FIELD(issuance, issuer);
    PRINT_FIELD(issuance, issuance_id);
    PRINT_FIELD(issuance, target);
    PRINT_FIELD(issuance, order);
    PRINT_FIELD(issuance, principal);
    PRINT_FIELD(issuance, invocation);
    PRINT_FIELD(issuance, scope);
    PRINT_FIELD(issuance, expires_unix_seconds);
    PRINT_FIELD(issuance, expires_nanoseconds);

    PRINT_TYPE(limits);
    PRINT_FIELD(limits, instructions);
    PRINT_FIELD(limits, frames);
    PRINT_FIELD(limits, aggregate_slots);
    PRINT_FIELD(limits, output_bytes);

    PRINT_TYPE(receipt);
    PRINT_FIELD(receipt, id);
    PRINT_FIELD(receipt, order);

    PRINT_TYPE(outcome);
    PRINT_FIELD(outcome, state);
    PRINT_FIELD(outcome, consumption);
    PRINT_FIELD(outcome, rejection);
    PRINT_FIELD(outcome, receipt);

    PRINT_TYPE(request);
    PRINT_FIELD(request, issuance);
    PRINT_FIELD(request, request_digest);

    PRINT_TYPE(reply);
    PRINT_FIELD(reply, request_digest);
    PRINT_FIELD(reply, outcome);

    PRINT_TYPE(invocation);
    PRINT_FIELD(invocation, envelope);
    PRINT_FIELD(invocation, receipt_pin);
    PRINT_FIELD(invocation, order);
    PRINT_FIELD(invocation, grant);
    PRINT_FIELD(invocation, issuance);
    PRINT_FIELD(invocation, limits);

    PRINT_TYPE(result);
    PRINT_FIELD(result, outcome);
    PRINT_FIELD(result, fault_code);

    return fflush(stdout) != 0 || ferror(stdout);
}
