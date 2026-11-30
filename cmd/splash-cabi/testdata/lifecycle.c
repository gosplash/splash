#define _POSIX_C_SOURCE 200809L

#include "splash_vm.h"
#include "fixture.h"

#include <assert.h>
#include <pthread.h>
#include <string.h>
#include <time.h>

static splash_vm_v1_handle new_invocation(void) {
    splash_vm_v1_handle token = 0;
    assert(splash_vm_v1_invocation_create(&token) == SPLASH_VM_V1_OK);
    assert(token != 0);
    return token;
}

static splash_vm_v1_handle new_instance(splash_vm_v1_handle app, splash_vm_v1_limits limits) {
    splash_vm_v1_result result;
    splash_vm_v1_handle instance = 0;
    assert(splash_vm_v1_instance_create(app, limits, &instance, &result) == SPLASH_VM_V1_OK);
    assert(result.output == NULL && result.code == NULL && result.detail == NULL);
    splash_vm_v1_result_dispose(&result);
    assert(instance != 0);
    return instance;
}

static void expect_output(splash_vm_v1_result result) {
    assert(result.output_len == 6 && memcmp(result.output, "ready\n", 6) == 0);
}

static void test_limits_and_result_lifetime(
    splash_vm_v1_handle app, splash_vm_v1_limits defaults, splash_vm_v1_handle instance) {
    splash_vm_v1_result result;
    splash_vm_v1_handle bad = 7;
    splash_vm_v1_limits too_wide = defaults;
    too_wide.frames = UINT64_MAX;
    assert(splash_vm_v1_instance_create(app, too_wide, &bad, &result) == SPLASH_VM_V1_INVALID_LIMITS);
    assert(bad == 0);
    splash_vm_v1_result_dispose(&result);
    too_wide = defaults;
    too_wide.output_bytes = UINT64_MAX;
    assert(splash_vm_v1_instance_create(app, too_wide, &bad, &result) == SPLASH_VM_V1_INVALID_LIMITS);
    splash_vm_v1_result_dispose(&result);

    splash_vm_v1_handle token = new_invocation();
    assert(splash_vm_v1_handle_release(0) == SPLASH_VM_V1_INVALID_HANDLE);
    assert(splash_vm_v1_instance_run(app, token, &result) == SPLASH_VM_V1_INVALID_HANDLE);
    splash_vm_v1_result_dispose(&result);
    assert(splash_vm_v1_invocation_cancel(instance) == SPLASH_VM_V1_INVALID_HANDLE);

    splash_vm_v1_handle zero = new_instance(app, (splash_vm_v1_limits){0});
    assert(splash_vm_v1_instance_run(zero, token, &result) == SPLASH_VM_V1_EXECUTION_FAULT);
    assert(result.code != NULL && strcmp(result.code, "SPLASH_VM_FRAME_LIMIT") == 0);
    assert(result.output == NULL && result.instruction_count == 0 && result.frame_depth == 0);
    splash_vm_v1_result_dispose(&result);
    assert(splash_vm_v1_handle_release(zero) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_handle_release(token) == SPLASH_VM_V1_OK);

    defaults.instructions = 4;
    splash_vm_v1_handle short_run = new_instance(app, defaults);
    assert(splash_vm_v1_handle_release(app) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_instance_create(app, defaults, &bad, &result) == SPLASH_VM_V1_INVALID_HANDLE);
    assert(bad == 0);
    splash_vm_v1_result_dispose(&result);
    token = new_invocation();
    assert(splash_vm_v1_instance_run(short_run, token, NULL) == SPLASH_VM_V1_INVALID_ARGUMENT);
    assert(splash_vm_v1_instance_run(short_run, token, &result) == SPLASH_VM_V1_EXECUTION_FAULT);
    assert(result.code != NULL && strcmp(result.code, "SPLASH_VM_INSTRUCTION_LIMIT") == 0);
    assert(result.detail != NULL && result.instruction_count == 4 && result.frame_depth == 1);
    assert(splash_vm_v1_handle_release(token) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_handle_release(short_run) == SPLASH_VM_V1_OK);
    expect_output(result);
    splash_vm_v1_result_dispose(&result);
    assert(result.output == NULL && result.output_len == 0 && result.code == NULL && result.detail == NULL);
    splash_vm_v1_result_dispose(&result);
    splash_vm_v1_result_dispose(NULL);

    token = new_invocation();
    assert(splash_vm_v1_invocation_cancel(token) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_invocation_cancel(token) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_instance_run(instance, token, &result) == SPLASH_VM_V1_CANCELED);
    assert(result.output == NULL && result.code == NULL && result.detail != NULL);
    splash_vm_v1_result_dispose(&result);
    assert(splash_vm_v1_instance_run(instance, token, &result) == SPLASH_VM_V1_INVOCATION_USED);
    splash_vm_v1_result_dispose(&result);

    splash_vm_v1_handle fresh = new_invocation();
    assert(fresh > token);
    assert(splash_vm_v1_invocation_cancel(token) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_handle_release(token) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_invocation_cancel(token) == SPLASH_VM_V1_INVALID_HANDLE);
    assert(splash_vm_v1_instance_run(instance, fresh, &result) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_handle_release(fresh) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_handle_release(instance) == SPLASH_VM_V1_OK);
    expect_output(result);
    splash_vm_v1_result_dispose(&result);
}

struct running {
    splash_vm_v1_handle instance;
    splash_vm_v1_handle invocation;
    splash_vm_v1_status status;
    splash_vm_v1_result result;
};

static void *run_in_thread(void *data) {
    struct running *run = data;
    for (int attempt = 0; attempt < 2000; attempt++) {
        run->status = splash_vm_v1_instance_run(run->instance, run->invocation, &run->result);
        if (run->status != SPLASH_VM_V1_BUSY) {
            break;
        }
        splash_vm_v1_result_dispose(&run->result);
        nanosleep(&(struct timespec){.tv_nsec = 1000000}, NULL);
    }
    return NULL;
}

static void test_active_run(splash_vm_v1_limits limits) {
    // A closed v1 function prints ready once and then jumps to itself.
    static const uint8_t loop[] = {
        'S','P','B','C', 1,0, 1,0, 30,0,0,0,
        0,0, 0,0, 1,0, 0,0,
        1,0, 0,0, 0,0, 3,0,
        1,4,0,5,0,'r','e','a','d','y', 18, 21,2,0,
    };
    splash_vm_v1_result result;
    splash_vm_v1_handle app;
    assert(splash_vm_v1_application_load(loop, sizeof(loop), &app, &result) == SPLASH_VM_V1_OK);
    splash_vm_v1_result_dispose(&result);
    limits.instructions = UINT64_MAX;
    splash_vm_v1_handle instance = new_instance(app, limits);
    assert(splash_vm_v1_handle_release(app) == SPLASH_VM_V1_OK);
    struct running run = {.instance = instance, .invocation = new_invocation()};
    pthread_t thread;
    assert(pthread_create(&thread, NULL, run_in_thread, &run) == 0);

    // A pre-canceled contender stays bounded even if it reaches the VM first.
    splash_vm_v1_handle contender = 0;
    for (int attempt = 0; attempt < 2000; attempt++) {
        contender = new_invocation();
        assert(splash_vm_v1_invocation_cancel(contender) == SPLASH_VM_V1_OK);
        splash_vm_v1_status status = splash_vm_v1_instance_run(instance, contender, &result);
        splash_vm_v1_result_dispose(&result);
        if (status == SPLASH_VM_V1_BUSY) {
            break;
        }
        assert(status == SPLASH_VM_V1_CANCELED);
        assert(splash_vm_v1_handle_release(contender) == SPLASH_VM_V1_OK);
        contender = 0;
        nanosleep(&(struct timespec){.tv_nsec = 1000000}, NULL);
    }
    assert(contender != 0);
    assert(splash_vm_v1_handle_release(instance) == SPLASH_VM_V1_BUSY);
    assert(splash_vm_v1_handle_release(run.invocation) == SPLASH_VM_V1_BUSY);
    assert(splash_vm_v1_invocation_cancel(run.invocation) == SPLASH_VM_V1_OK);
    assert(pthread_join(thread, NULL) == 0);
    assert(run.status == SPLASH_VM_V1_CANCELED);
    if (run.result.output_len != 0) {
        expect_output(run.result);
    }
    splash_vm_v1_result_dispose(&run.result);
    assert(splash_vm_v1_handle_release(run.invocation) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_instance_run(instance, contender, &result) == SPLASH_VM_V1_CANCELED);
    splash_vm_v1_result_dispose(&result);
    assert(splash_vm_v1_handle_release(contender) == SPLASH_VM_V1_OK);
    assert(splash_vm_v1_handle_release(instance) == SPLASH_VM_V1_OK);
}

int main(int argc, char **argv) {
    assert(argc == 3);
    splash_vm_v1_limits limits;
    assert(splash_vm_v1_abi_version() == 1);
    assert(splash_vm_v1_default_limits(&limits) == SPLASH_VM_V1_OK);
    assert(limits.instructions == 1000000 && limits.frames == 256);
    assert(limits.aggregate_slots == 1000000 && limits.output_bytes == 128 * 1024);
    assert(splash_vm_v1_default_limits(NULL) == SPLASH_VM_V1_INVALID_ARGUMENT);
    assert(splash_vm_v1_invocation_create(NULL) == SPLASH_VM_V1_INVALID_ARGUMENT);

    size_t size;
    uint8_t *data = read_fixture(argv[2], &size);
    assert(data != NULL);
    splash_vm_v1_result result;
    splash_vm_v1_handle app = 7;
    assert(splash_vm_v1_application_load(data, size, &app, &result) == SPLASH_VM_V1_INVALID_ARTIFACT);
    assert(app == 0 && result.output == NULL && result.code == NULL && result.detail != NULL);
    assert(strstr(result.detail, "unsupported closed bytecode profile") != NULL);
    splash_vm_v1_result_dispose(&result);
    free(data);

    data = read_fixture(argv[1], &size);
    assert(data != NULL);
    assert(splash_vm_v1_application_load(NULL, 0, &app, &result) == SPLASH_VM_V1_INVALID_ARGUMENT);
    splash_vm_v1_result_dispose(&result);
    assert(splash_vm_v1_application_load(data, 1, &app, &result) == SPLASH_VM_V1_INVALID_ARTIFACT);
    splash_vm_v1_result_dispose(&result);
    assert(splash_vm_v1_application_load(data, size, NULL, &result) == SPLASH_VM_V1_INVALID_ARGUMENT);
    splash_vm_v1_result_dispose(&result);
    assert(splash_vm_v1_application_load(data, size, &app, NULL) == SPLASH_VM_V1_INVALID_ARGUMENT);
    assert(app == 0);
    static const uint8_t oversized[256 * 1024 + 1] = {0};
    assert(splash_vm_v1_application_load(oversized, sizeof(oversized), &app, &result) ==
           SPLASH_VM_V1_INVALID_ARGUMENT);
    splash_vm_v1_result_dispose(&result);

    assert(splash_vm_v1_application_load(data, size, &app, &result) == SPLASH_VM_V1_OK);
    assert(result.output == NULL && result.code == NULL && result.detail == NULL);
    splash_vm_v1_result_dispose(&result);
    memset(data, 0, size);
    free(data);
    splash_vm_v1_handle instance = new_instance(app, limits);
    test_limits_and_result_lifetime(app, limits, instance);
    test_active_run(limits);
    return 0;
}
