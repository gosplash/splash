#include "splash_vm.h"
#include "fixture.h"

#include <errno.h>
#include <stdbool.h>
#include <string.h>

static bool parse_limit(const char *text, uint64_t *value) {
    char *end;
    errno = 0;
    unsigned long long parsed = strtoull(text, &end, 10);
    if (text[0] < '0' || text[0] > '9' || *end != '\0' || errno != 0 || parsed > UINT64_MAX) {
        return false;
    }
    *value = (uint64_t)parsed;
    return true;
}

static void report(splash_vm_v1_status status, splash_vm_v1_result result) {
    if (result.code != NULL) {
        fprintf(stderr, "%s: ", result.code);
    }
    if (result.detail != NULL) {
        fprintf(stderr, "%s\n", result.detail);
    } else {
        fprintf(stderr, "Splash status %u\n", status);
    }
}

static int execute(const char *path, splash_vm_v1_limits limits, bool canceled) {
    size_t size;
    uint8_t *data = read_fixture(path, &size);
    if (data == NULL) {
        fputs("could not read bounded artifact\n", stderr);
        return 1;
    }
    splash_vm_v1_result result;
    splash_vm_v1_handle app, instance, invocation;
    splash_vm_v1_status status = splash_vm_v1_application_load(data, size, &app, &result);
    free(data);
    if (status != SPLASH_VM_V1_OK) {
        report(status, result);
        splash_vm_v1_result_dispose(&result);
        return 1;
    }
    splash_vm_v1_result_dispose(&result);
    status = splash_vm_v1_instance_create(app, limits, &instance, &result);
    splash_vm_v1_handle_release(app);
    if (status != SPLASH_VM_V1_OK) {
        report(status, result);
        splash_vm_v1_result_dispose(&result);
        return 1;
    }
    splash_vm_v1_result_dispose(&result);

    status = splash_vm_v1_invocation_create(&invocation);
    if (status == SPLASH_VM_V1_OK) {
        if (canceled) {
            splash_vm_v1_invocation_cancel(invocation);
        }
        status = splash_vm_v1_instance_run(instance, invocation, &result);
        splash_vm_v1_handle_release(invocation);
    }
    splash_vm_v1_handle_release(instance);
    bool wrote = result.output_len == 0 ||
                 fwrite(result.output, 1, (size_t)result.output_len, stdout) == result.output_len;
    if (status != SPLASH_VM_V1_OK) {
        report(status, result);
    }
    splash_vm_v1_result_dispose(&result);
    return status == SPLASH_VM_V1_OK && wrote ? 0 : 1;
}

int main(int argc, char **argv) {
    splash_vm_v1_limits limits;
    if (splash_vm_v1_default_limits(&limits) != SPLASH_VM_V1_OK) {
        return 1;
    }
    bool canceled = false;
    for (int i = 1; i < argc - 1; i++) {
        if (strcmp(argv[i], "--pre-canceled") == 0) {
            canceled = true;
            continue;
        }
        uint64_t *limit = NULL;
        if (strcmp(argv[i], "--max-instructions") == 0) {
            limit = &limits.instructions;
        } else if (strcmp(argv[i], "--max-aggregate-slots") == 0) {
            limit = &limits.aggregate_slots;
        } else if (strcmp(argv[i], "--max-output-bytes") == 0) {
            limit = &limits.output_bytes;
        }
        if (limit == NULL || ++i >= argc - 1 || !parse_limit(argv[i], limit)) {
            fputs("invalid fixture limits\n", stderr);
            return 1;
        }
    }
    if (argc < 2) {
        fputs("expected a closed artifact\n", stderr);
        return 1;
    }
    return execute(argv[argc - 1], limits, canceled);
}
