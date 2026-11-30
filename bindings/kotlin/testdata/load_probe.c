#include "splash_vm.h"

// The binding resolves every v1 symbol. Make each native application load observable.
uint32_t splash_vm_v1_abi_version(void) { return 1; }

splash_vm_v1_status splash_vm_v1_application_load(
    splash_vm_v1_bytes data, uint64_t size, splash_vm_v1_handle *out, splash_vm_v1_result *result) {
    (void)data;
    (void)size;
    *out = 0;
    *result = (splash_vm_v1_result){0};
    return SPLASH_VM_V1_INVALID_ARTIFACT;
}

splash_vm_v1_status splash_vm_v1_default_limits(splash_vm_v1_limits *out) {
    (void)out;
    return SPLASH_VM_V1_INVALID_ARGUMENT;
}

splash_vm_v1_status splash_vm_v1_instance_create(
    splash_vm_v1_handle application, splash_vm_v1_limits limits,
    splash_vm_v1_handle *out, splash_vm_v1_result *result) {
    (void)application;
    (void)limits;
    (void)out;
    (void)result;
    return SPLASH_VM_V1_INVALID_ARGUMENT;
}

splash_vm_v1_status splash_vm_v1_invocation_create(splash_vm_v1_handle *out) {
    (void)out;
    return SPLASH_VM_V1_INVALID_ARGUMENT;
}

splash_vm_v1_status splash_vm_v1_invocation_cancel(splash_vm_v1_handle invocation) {
    (void)invocation;
    return SPLASH_VM_V1_INVALID_ARGUMENT;
}

splash_vm_v1_status splash_vm_v1_instance_run(
    splash_vm_v1_handle instance, splash_vm_v1_handle invocation, splash_vm_v1_result *result) {
    (void)instance;
    (void)invocation;
    (void)result;
    return SPLASH_VM_V1_INVALID_ARGUMENT;
}

splash_vm_v1_status splash_vm_v1_handle_release(splash_vm_v1_handle handle) {
    (void)handle;
    return SPLASH_VM_V1_INVALID_ARGUMENT;
}

void splash_vm_v1_result_dispose(splash_vm_v1_result *result) {
    (void)result;
}
