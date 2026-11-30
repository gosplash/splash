#include <stddef.h>
#include <stdio.h>

#include "splash_vm.h"

int main(void) {
    printf("%zu %zu %zu\n", sizeof(splash_vm_v1_status), sizeof(splash_vm_v1_handle), sizeof(void *));
    printf("%zu %zu %zu %zu %zu %zu\n",
           sizeof(splash_vm_v1_limits), _Alignof(splash_vm_v1_limits),
           offsetof(splash_vm_v1_limits, instructions), offsetof(splash_vm_v1_limits, frames),
           offsetof(splash_vm_v1_limits, aggregate_slots), offsetof(splash_vm_v1_limits, output_bytes));
    printf("%zu %zu %zu %zu %zu %zu %zu %zu\n",
           sizeof(splash_vm_v1_result), _Alignof(splash_vm_v1_result),
           offsetof(splash_vm_v1_result, output), offsetof(splash_vm_v1_result, output_len),
           offsetof(splash_vm_v1_result, code), offsetof(splash_vm_v1_result, detail),
           offsetof(splash_vm_v1_result, instruction_count), offsetof(splash_vm_v1_result, frame_depth));
    printf("%d %d %d %d %d %d %d %d %d %d\n",
           SPLASH_VM_V1_OK, SPLASH_VM_V1_INVALID_ARGUMENT, SPLASH_VM_V1_INVALID_ARTIFACT,
           SPLASH_VM_V1_INVALID_LIMITS, SPLASH_VM_V1_INVALID_HANDLE, SPLASH_VM_V1_BUSY,
           SPLASH_VM_V1_INVOCATION_USED, SPLASH_VM_V1_CANCELED, SPLASH_VM_V1_EXECUTION_FAULT,
           SPLASH_VM_V1_HANDLE_EXHAUSTED);
    printf("%d\n", SPLASH_VM_V1_MAX_CLOSED_ARTIFACT_BYTES);
}
