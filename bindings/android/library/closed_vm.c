#include "splash_vm.h"

#include <inttypes.h>
#include <jni.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>

// Match the override flags in ClosedVm.Limits.
enum {
    INSTRUCTIONS = 1,
    AGGREGATE_SLOTS = 2,
    FRAMES = 4,
    OUTPUT_BYTES = 8
};

static const char state_error[] = "java/lang/IllegalStateException";

static void throw_exception(JNIEnv *env, const char *name, const char *message) {
    jclass type = (*env)->FindClass(env, name);
    if (type != NULL) {
        (*env)->ThrowNew(env, type, message);
    }
}

static jbyteArray copy_bytes(JNIEnv *env, const void *data, uint64_t length) {
    if (length > INT32_MAX || (length != 0 && data == NULL)) {
        throw_exception(env, state_error, "invalid VM result byte span");
        return NULL;
    }
    jbyteArray bytes = (*env)->NewByteArray(env, (jsize)length);
    if (bytes != NULL && length != 0) {
        (*env)->SetByteArrayRegion(env, bytes, 0, (jsize)length, data);
        if ((*env)->ExceptionCheck(env)) {
            return NULL;
        }
    }
    return bytes;
}

static jbyteArray diagnostic_bytes(
    JNIEnv *env, splash_vm_v1_status status, const splash_vm_v1_result *result) {
    if (status == SPLASH_VM_V1_OK) {
        return copy_bytes(env, NULL, 0);
    }
    char fallback[32];
    snprintf(fallback, sizeof(fallback), "Splash status %" PRIu32, status);
    const char *detail = result->detail == NULL ? fallback : result->detail;
    const char *code = result->code == NULL ? "" : result->code;
    const char *separator = result->code == NULL ? "" : ": ";
    // Match the C consumer without decoding or re-encoding its UTF-8 bytes.
    int length = snprintf(NULL, 0, "%s%s%s\n", code, separator, detail);
    if (length < 0) {
        throw_exception(env, state_error, "could not format VM diagnostic");
        return NULL;
    }
    char *message = malloc((size_t)length + 1);
    if (message == NULL) {
        throw_exception(env, state_error, "could not allocate VM diagnostic");
        return NULL;
    }
    snprintf(message, (size_t)length + 1, "%s%s%s\n", code, separator, detail);
    jbyteArray diagnostic = copy_bytes(env, message, (uint64_t)length);
    free(message);
    return diagnostic;
}

static jobject java_result(
    JNIEnv *env, splash_vm_v1_status status, const splash_vm_v1_result *result) {
    jbyteArray output = copy_bytes(env, result->output, result->output_len);
    if (output == NULL) {
        return NULL;
    }
    jbyteArray diagnostic = diagnostic_bytes(env, status, result);
    if (diagnostic == NULL) {
        return NULL;
    }
    jclass type = (*env)->FindClass(env, "dev/gosplash/android/ClosedVm$Result");
    if (type == NULL) {
        return NULL;
    }
    jmethodID constructor = (*env)->GetMethodID(env, type, "<init>", "(I[B[B)V");
    if (constructor == NULL) {
        return NULL;
    }
    jint exit_status = status == SPLASH_VM_V1_OK ? 0 : 1;
    return (*env)->NewObject(env, type, constructor, exit_status, output, diagnostic);
}

static bool release_handle(splash_vm_v1_handle handle) {
    return handle == 0 || splash_vm_v1_handle_release(handle) == SPLASH_VM_V1_OK;
}

JNIEXPORT jobject JNICALL Java_dev_gosplash_android_ClosedVm_runNative(
    JNIEnv *env, jclass type, jbyteArray artifact, jint overrides,
    jlong instructions, jlong aggregate_slots, jlong frames, jlong output_bytes, jboolean pre_canceled) {
    (void)type;
    if (splash_vm_v1_abi_version() != 1 || artifact == NULL) {
        throw_exception(env, state_error, "invalid closed ABI version or missing artifact");
        return NULL;
    }
    jsize length = (*env)->GetArrayLength(env, artifact);
    if (length <= 0 || length > SPLASH_VM_V1_MAX_CLOSED_ARTIFACT_BYTES) {
        throw_exception(env, "java/lang/IllegalArgumentException", "invalid closed artifact length");
        return NULL;
    }
    splash_vm_v1_limits limits;
    if (splash_vm_v1_default_limits(&limits) != SPLASH_VM_V1_OK) {
        throw_exception(env, state_error, "could not get VM default limits");
        return NULL;
    }
    if (overrides & INSTRUCTIONS) {
        limits.instructions = (uint64_t)instructions;
    }
    if (overrides & AGGREGATE_SLOTS) {
        limits.aggregate_slots = (uint64_t)aggregate_slots;
    }
    if (overrides & FRAMES) {
        limits.frames = (uint64_t)frames;
    }
    if (overrides & OUTPUT_BYTES) {
        limits.output_bytes = (uint64_t)output_bytes;
    }
    jbyte *data = (*env)->GetByteArrayElements(env, artifact, NULL);
    if (data == NULL) {
        return NULL;
    }
    splash_vm_v1_result result = {0};
    splash_vm_v1_handle application = 0;
    splash_vm_v1_handle instance = 0;
    splash_vm_v1_handle invocation = 0;
    const char *failure = NULL;
    splash_vm_v1_status status =
        splash_vm_v1_application_load((const uint8_t *)data, (uint64_t)length, &application, &result);
    (*env)->ReleaseByteArrayElements(env, artifact, data, JNI_ABORT);
    if (status != SPLASH_VM_V1_OK) {
        if (status != SPLASH_VM_V1_INVALID_ARTIFACT) {
            failure = "could not load application";
        }
        goto finish;
    }
    splash_vm_v1_result_dispose(&result);
    status = splash_vm_v1_instance_create(application, limits, &instance, &result);
    if (status != SPLASH_VM_V1_OK) {
        if (status != SPLASH_VM_V1_INVALID_LIMITS) {
            failure = "could not create instance";
        }
        goto finish;
    }
    splash_vm_v1_result_dispose(&result);
    status = splash_vm_v1_invocation_create(&invocation);
    if (status != SPLASH_VM_V1_OK) {
        failure = "could not create invocation";
        goto finish;
    }
    if (pre_canceled) {
        status = splash_vm_v1_invocation_cancel(invocation);
        if (status != SPLASH_VM_V1_OK) {
            failure = "could not cancel invocation";
            goto finish;
        }
    }
    status = splash_vm_v1_instance_run(instance, invocation, &result);
    if (status != SPLASH_VM_V1_OK && status != SPLASH_VM_V1_CANCELED
        && status != SPLASH_VM_V1_EXECUTION_FAULT) {
        failure = "could not run instance";
    }

finish: {
        // Release all live handles even when a release or an earlier step fails.
        bool invocation_released = release_handle(invocation);
        bool instance_released = release_handle(instance);
        bool application_released = release_handle(application);
        jobject response = NULL;
        if (failure != NULL) {
            char message[96];
            snprintf(message, sizeof(message), "%s (Splash status %" PRIu32 ")", failure, status);
            throw_exception(env, state_error, message);
        } else if (!invocation_released || !instance_released || !application_released) {
            throw_exception(env, state_error, "could not release all VM handles");
        } else {
            response = java_result(env, status, &result);
        }
        splash_vm_v1_result_dispose(&result);
        return response;
    }
}
