#define _POSIX_C_SOURCE 200809L

#include "splash_warehouse.h"

#include <jni.h>
#include <stdbool.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

enum {
    IDENTITY_COUNT = 6,
    ORDER_WORDS = 4,
    REPLY_WORDS = 4,
    REPORT_WORDS = 10,
    MODE_COMMIT = 0,
    MODE_WRONG_PIN = 1,
    MODE_LOST = 2,
    MODE_POST_FAULT = 3,
};

static const char binding_prefix[] = "splash-durable-reservation-batch-v1";
static const char commit_role[] = "commit";
static const char reserve_operation[] = "inventory.reserve_batch";
static const char invalid_argument[] = "java/lang/IllegalArgumentException";
static const char illegal_state[] = "java/lang/IllegalStateException";

enum {
    // Six text lengths and nine fixed integer fields, followed by scope entries.
    BINDING_CAPACITY = sizeof(binding_prefix)
        + 4 * SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES
        + 2 * SPLASH_WAREHOUSE_V1_DIGEST_SIZE
        + sizeof(commit_role) - 1 + sizeof(reserve_operation) - 1
        + (15 + SPLASH_WAREHOUSE_V1_MAX_SCOPE) * sizeof(uint64_t),
};

typedef struct {
    JavaVM *vm;
    jobject receiver;
    jmethodID reserve;
    jint mode;
    jlong count;
    jthrowable exception;
    const char *failure;
} callback_context;

static void throw_exception(JNIEnv *env, const char *name, const char *message) {
    jclass type = (*env)->FindClass(env, name);
    if (type != NULL) {
        (*env)->ThrowNew(env, type, message);
        (*env)->DeleteLocalRef(env, type);
    }
}

static jsize checked_length(JNIEnv *env, jarray array, jsize minimum, jsize maximum,
                            const char *message) {
    if (array != NULL) {
        jsize length = (*env)->GetArrayLength(env, array);
        if (length >= minimum && length <= maximum) {
            return length;
        }
    }
    throw_exception(env, invalid_argument, message);
    return -1;
}

static bool read_bytes(JNIEnv *env, jbyteArray array, void *data, jsize length) {
    (*env)->GetByteArrayRegion(env, array, 0, length, data);
    return !(*env)->ExceptionCheck(env);
}

static bool read_digest(JNIEnv *env, jbyteArray array, splash_warehouse_v1_digest *digest) {
    const jsize size = SPLASH_WAREHOUSE_V1_DIGEST_SIZE;
    return checked_length(env, array, size, size, "invalid Warehouse digest size") == size
        && read_bytes(env, array, digest->bytes, size);
}

static bool read_identities(JNIEnv *env, jobjectArray arrays, splash_warehouse_v1_invocation *input,
                            uint8_t data[IDENTITY_COUNT][SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES]) {
    if (checked_length(env, arrays, IDENTITY_COUNT, IDENTITY_COUNT,
                       "expected six Warehouse identities") < 0) {
        return false;
    }
    splash_warehouse_v1_span *spans[] = {
        &input->grant.principal, &input->grant.invocation, &input->issuance.issuer,
        &input->issuance.issuance_id, &input->issuance.principal, &input->issuance.invocation,
    };
    for (jsize i = 0; i < IDENTITY_COUNT; ++i) {
        jbyteArray array = (*env)->GetObjectArrayElement(env, arrays, i);
        if ((*env)->ExceptionCheck(env)) {
            return false;
        }
        jsize length = checked_length(env, array, 1, SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES,
                                      "invalid Warehouse identity size");
        bool copied = length > 0 && read_bytes(env, array, data[i], length);
        (*env)->DeleteLocalRef(env, array);
        if (!copied) {
            return false;
        }
        *spans[i] = (splash_warehouse_v1_span){data[i], (uint64_t)length};
    }
    return true;
}

static bool read_scope(JNIEnv *env, jlongArray array, splash_warehouse_v1_scope *scope) {
    jsize length = checked_length(env, array, 1, SPLASH_WAREHOUSE_V1_MAX_SCOPE,
                                  "invalid Warehouse scope size");
    if (length < 0) {
        return false;
    }
    jlong skus[SPLASH_WAREHOUSE_V1_MAX_SCOPE];
    (*env)->GetLongArrayRegion(env, array, 0, length, skus);
    if ((*env)->ExceptionCheck(env)) {
        return false;
    }
    scope->count = (uint32_t)length;
    for (jsize i = 0; i < length; ++i) {
        scope->skus[i] = skus[i];
    }
    return true;
}

static bool read_longs(JNIEnv *env, jlongArray array, jlong *words, jsize length,
                       const char *message) {
    if (checked_length(env, array, length, length, message) < 0) {
        return false;
    }
    (*env)->GetLongArrayRegion(env, array, 0, length, words);
    return !(*env)->ExceptionCheck(env);
}

static bool read_order(JNIEnv *env, jlongArray array, splash_warehouse_v1_order *order) {
    jlong lines[ORDER_WORDS];
    if (!read_longs(env, array, lines, ORDER_WORDS, "expected two ordered Warehouse lines")) {
        return false;
    }
    order->lines[0] = (splash_warehouse_v1_line){lines[0], lines[1]};
    order->lines[1] = (splash_warehouse_v1_line){lines[2], lines[3]};
    return true;
}

static jlongArray copy_longs(JNIEnv *env, const jlong *data, jsize length) {
    jlongArray array = (*env)->NewLongArray(env, length);
    if (array != NULL) {
        (*env)->SetLongArrayRegion(env, array, 0, length, data);
        if ((*env)->ExceptionCheck(env)) {
            return NULL;
        }
    }
    return array;
}

static jbyteArray copy_bytes(JNIEnv *env, const void *data, jsize length) {
    jbyteArray array = (*env)->NewByteArray(env, length);
    if (array != NULL) {
        (*env)->SetByteArrayRegion(env, array, 0, length, data);
        if ((*env)->ExceptionCheck(env)) {
            return NULL;
        }
    }
    return array;
}

static void append_bytes(uint8_t **next, const void *data, size_t length) {
    memcpy(*next, data, length);
    *next += length;
}

static void append_word(uint8_t **next, uint64_t number) {
    for (int shift = 56; shift >= 0; shift -= 8) {
        *(*next)++ = (uint8_t)(number >> shift);
    }
}

static void append_text(uint8_t **next, const void *data, uint64_t length) {
    append_word(next, length);
    append_bytes(next, data, (size_t)length);
}

static bool valid_identity(splash_warehouse_v1_span span) {
    return span.data != NULL && span.size > 0 && span.size <= SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES;
}

static size_t encode_binding(uint8_t data[BINDING_CAPACITY], const splash_warehouse_v1_issuance *issued) {
    if (issued->target.role != SPLASH_WAREHOUSE_V1_ROLE_COMMIT
        || !valid_identity(issued->issuer) || !valid_identity(issued->issuance_id)
        || !valid_identity(issued->principal) || !valid_identity(issued->invocation)
        || issued->scope.count == 0 || issued->scope.count > SPLASH_WAREHOUSE_V1_MAX_SCOPE
        || issued->expires_nanoseconds >= 1000000000) {
        return 0;
    }
    // Encode the checked callback issuance in the v1 durable reservation format.
    uint8_t *next = data;
    append_bytes(&next, binding_prefix, sizeof(binding_prefix));
    append_text(&next, issued->issuer.data, issued->issuer.size);
    append_text(&next, issued->issuance_id.data, issued->issuance_id.size);
    append_bytes(&next, issued->target.receipt_digest.bytes, SPLASH_WAREHOUSE_V1_DIGEST_SIZE);
    append_text(&next, commit_role, sizeof(commit_role) - 1);
    append_bytes(&next, issued->target.artifact_digest.bytes, SPLASH_WAREHOUSE_V1_DIGEST_SIZE);
    append_text(&next, reserve_operation, sizeof(reserve_operation) - 1);
    append_word(&next, 1);
    append_word(&next, 2);
    for (size_t i = 0; i < 2; ++i) {
        append_word(&next, (uint64_t)issued->order.lines[i].sku);
        append_word(&next, (uint64_t)issued->order.lines[i].quantity);
    }
    append_word(&next, issued->scope.count);
    for (uint32_t i = 0; i < issued->scope.count; ++i) {
        append_word(&next, (uint64_t)issued->scope.skus[i]);
    }
    append_text(&next, issued->principal.data, issued->principal.size);
    append_text(&next, issued->invocation.data, issued->invocation.size);
    append_word(&next, (uint64_t)issued->expires_unix_seconds);
    append_word(&next, issued->expires_nanoseconds);
    return (size_t)(next - data);
}

static bool valid_reply(const jlong words[REPLY_WORDS]) {
    switch (words[0]) {
    case SPLASH_WAREHOUSE_V1_NO_DISPATCH:
        return words[1] == SPLASH_WAREHOUSE_V1_UNCONSUMED
            && words[2] == SPLASH_WAREHOUSE_V1_NO_REJECTION && words[3] == 0;
    case SPLASH_WAREHOUSE_V1_COMMITTED:
        return words[1] == SPLASH_WAREHOUSE_V1_CONSUMED
            && words[2] == SPLASH_WAREHOUSE_V1_NO_REJECTION && words[3] > 0;
    case SPLASH_WAREHOUSE_V1_REJECTED:
        return words[1] == SPLASH_WAREHOUSE_V1_CONSUMED
            && words[2] >= SPLASH_WAREHOUSE_V1_INSUFFICIENT_STOCK
            && words[2] <= SPLASH_WAREHOUSE_V1_RECEIPT_EXHAUSTED && words[3] == 0;
    default:
        return false;
    }
}

static bool java_reserve(JNIEnv *env, callback_context *context, const splash_warehouse_v1_request *request,
                         jlong words[REPLY_WORDS]) {
    const splash_warehouse_v1_issuance *issued = &request->issuance;
    uint8_t binding[BINDING_CAPACITY];
    size_t size = encode_binding(binding, issued);
    if (size == 0) {
        return false;
    }
    jbyteArray data = copy_bytes(env, binding, (jsize)size);
    if (data == NULL) {
        return false;
    }
    jbyteArray digest = copy_bytes(env, request->request_digest.bytes, SPLASH_WAREHOUSE_V1_DIGEST_SIZE);
    if (digest == NULL) {
        return false;
    }
    jbyteArray issuer = copy_bytes(env, issued->issuer.data, (jsize)issued->issuer.size);
    if (issuer == NULL) {
        return false;
    }
    jbyteArray issuance_id = copy_bytes(env, issued->issuance_id.data, (jsize)issued->issuance_id.size);
    if (issuance_id == NULL) {
        return false;
    }
    const jlong lines[ORDER_WORDS] = {
        issued->order.lines[0].sku, issued->order.lines[0].quantity,
        issued->order.lines[1].sku, issued->order.lines[1].quantity,
    };
    jlongArray order = copy_longs(env, lines, ORDER_WORDS);
    if (order == NULL) {
        return false;
    }
    jlongArray result = (*env)->CallObjectMethod(env, context->receiver, context->reserve,
                                                data, digest, issuer, issuance_id, order,
                                                (jlong)issued->expires_unix_seconds,
                                                (jint)issued->expires_nanoseconds);
    return !(*env)->ExceptionCheck(env)
        && read_longs(env, result, words, REPLY_WORDS, "invalid Warehouse store reply size")
        && valid_reply(words);
}

static void save_callback_exception(JNIEnv *env, callback_context *context) {
    jthrowable exception = (*env)->ExceptionOccurred(env);
    if (exception != NULL) {
        (*env)->ExceptionClear(env);
        context->exception = (*env)->NewGlobalRef(env, exception);
        (*env)->DeleteLocalRef(env, exception);
        if ((*env)->ExceptionCheck(env)) {
            (*env)->ExceptionClear(env);
        }
    }
}

static uint32_t reserve(void *opaque, const splash_warehouse_v1_request *request,
                        splash_warehouse_v1_reply *reply) {
    callback_context *context = opaque;
    ++context->count;
    if (context->count != 1) {
        context->failure = "unexpected second Warehouse callback";
        return 1;
    }
    JavaVM *vm = context->vm;
    JNIEnv *env = NULL;
    jint state = (*vm)->GetEnv(vm, (void **)&env, JNI_VERSION_1_6);
    bool attached = state == JNI_EDETACHED;
    if (attached) {
        state = (*vm)->AttachCurrentThread(vm, (void *)&env, NULL);
    }
    if (state != JNI_OK) {
        context->failure = "could not get Warehouse callback JNI environment";
        return 1;
    }
    // A callback on an attached native thread has no Java method frame to own locals.
    bool frame = (*env)->PushLocalFrame(env, 16) == JNI_OK;
    jlong words[REPLY_WORDS];
    bool valid = frame && java_reserve(env, context, request, words);
    if (!valid) {
        context->failure = "Warehouse store callback failed";
        save_callback_exception(env, context);
    }
    if (frame) {
        (*env)->PopLocalFrame(env, NULL);
    }
    if (attached) {
        (*vm)->DetachCurrentThread(vm);
    }
    if (!valid) {
        return 1;
    }
    if (context->mode == MODE_LOST) {
        if (words[0] != SPLASH_WAREHOUSE_V1_COMMITTED) {
            context->failure = "cannot lose a Warehouse reply before a confirmed commit";
        }
        return 1;
    }

    *reply = (splash_warehouse_v1_reply){
        .request_digest = request->request_digest,
        .outcome = {
            .state = (uint32_t)words[0],
            .consumption = (uint32_t)words[1],
            .rejection = (uint32_t)words[2],
        },
    };
    if (words[0] == SPLASH_WAREHOUSE_V1_COMMITTED) {
        reply->outcome.receipt = (splash_warehouse_v1_receipt){words[3], request->issuance.order};
    }
    return 0;
}

JNIEXPORT jlongArray JNICALL Java_dev_gosplash_governed_Probe_invoke(
    JNIEnv *env, jobject receiver, jbyteArray envelope, jbyteArray pin, jbyteArray issued_receipt,
    jbyteArray artifact, jobjectArray identities, jlongArray grant_scope, jlongArray issue_scope,
    jlongArray order, jlongArray issue_order, jlong seconds, jint nanos, jint mode, jbyteArray fault_out) {
    splash_warehouse_v1_invocation input = {
        .grant = {.role = SPLASH_WAREHOUSE_V1_ROLE_COMMIT},
        .issuance = {
            .target = {.role = SPLASH_WAREHOUSE_V1_ROLE_COMMIT},
            .expires_unix_seconds = seconds,
            .expires_nanoseconds = (uint32_t)nanos,
        },
    };
    if (mode < MODE_COMMIT || mode > MODE_POST_FAULT || nanos < 0 || nanos >= 1000000000) {
        throw_exception(env, invalid_argument, "invalid Warehouse probe mode or expiry");
        return NULL;
    }
    if (splash_warehouse_v1_abi_version() != 1
        || splash_warehouse_v1_default_limits(&input.limits) != SPLASH_WAREHOUSE_V1_OK) {
        throw_exception(env, illegal_state, "invalid Warehouse ABI version or default limits");
        return NULL;
    }
    jsize length = checked_length(env, envelope, 1, SPLASH_WAREHOUSE_V1_MAX_ENVELOPE_BYTES,
                                  "invalid Warehouse envelope size");
    const jsize fault_size = SPLASH_WAREHOUSE_V1_FAULT_CODE_SIZE;
    uint8_t identity_data[IDENTITY_COUNT][SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES];
    if (length < 0 || checked_length(env, fault_out, fault_size, fault_size, "invalid fault buffer size") < 0
        || !read_digest(env, pin, &input.receipt_pin)
        || !read_digest(env, issued_receipt, &input.issuance.target.receipt_digest)
        || !read_digest(env, artifact, &input.issuance.target.artifact_digest)
        || !read_identities(env, identities, &input, identity_data)
        || !read_scope(env, grant_scope, &input.grant.scope)
        || !read_scope(env, issue_scope, &input.issuance.scope)
        || !read_order(env, order, &input.order)
        || !read_order(env, issue_order, &input.issuance.order)) {
        return NULL;
    }
    if (mode == MODE_WRONG_PIN) {
        input.receipt_pin.bytes[0] ^= 1;
    }
    if (mode == MODE_POST_FAULT) {
        input.limits.output_bytes = 92;
    }
    callback_context context = {.mode = mode};
    if ((*env)->GetJavaVM(env, &context.vm) != JNI_OK) {
        throw_exception(env, illegal_state, "could not get Warehouse Java VM");
        return NULL;
    }
    jclass type = (*env)->GetObjectClass(env, receiver);
    if (type == NULL) {
        return NULL;
    }
    context.reserve = (*env)->GetMethodID(env, type, "reserve", "([B[B[B[B[JJI)[J");
    if (context.reserve == NULL) {
        return NULL;
    }
    uint8_t *envelope_data = malloc((size_t)length);
    if (envelope_data == NULL) {
        throw_exception(env, "java/lang/OutOfMemoryError", "could not allocate Warehouse envelope");
        return NULL;
    }
    if (!read_bytes(env, envelope, envelope_data, length)) {
        free(envelope_data);
        return NULL;
    }
    context.receiver = (*env)->NewGlobalRef(env, receiver);
    if (context.receiver == NULL) {
        free(envelope_data);
        return NULL;
    }
    input.envelope = (splash_warehouse_v1_span){envelope_data, (uint64_t)length};
    splash_warehouse_v1_result result;
    splash_warehouse_v1_status status = splash_warehouse_v1_commit(&input, reserve, &context, &result);
    (*env)->DeleteGlobalRef(env, context.receiver);
    free(envelope_data);

    if (context.exception != NULL) {
        (*env)->Throw(env, context.exception);
        (*env)->DeleteGlobalRef(env, context.exception);
        return NULL;
    }
    if (context.failure != NULL) {
        throw_exception(env, illegal_state, context.failure);
        return NULL;
    }
    (*env)->SetByteArrayRegion(env, fault_out, 0, fault_size, (const jbyte *)result.fault_code);
    if ((*env)->ExceptionCheck(env)) {
        return NULL;
    }
    const splash_warehouse_v1_outcome *outcome = &result.outcome;
    const splash_warehouse_v1_order *confirmed = &outcome->receipt.order;
    const jlong words[REPORT_WORDS] = {
        status, outcome->state, outcome->consumption, outcome->rejection, outcome->receipt.id, context.count,
        confirmed->lines[0].sku, confirmed->lines[0].quantity,
        confirmed->lines[1].sku, confirmed->lines[1].quantity,
    };
    return copy_longs(env, words, REPORT_WORDS);
}

JNIEXPORT jlongArray JNICALL Java_dev_gosplash_governed_WarehouseSQLite_realtime(JNIEnv *env, jclass type) {
    (void)type;
    struct timespec now;
    if (clock_gettime(CLOCK_REALTIME, &now) != 0) {
        throw_exception(env, illegal_state, "could not read Warehouse realtime clock");
        return NULL;
    }
    const jlong words[] = {now.tv_sec, now.tv_nsec};
    return copy_longs(env, words, 2);
}
