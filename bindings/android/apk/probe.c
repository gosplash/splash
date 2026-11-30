#include <jni.h>
#include <stdlib.h>

int splash_probe_lifecycle_main(int argc, char **argv);

static char *copy_path(JNIEnv *env, jbyteArray utf8) {
    jsize length = (*env)->GetArrayLength(env, utf8);
    char *path = malloc((size_t)length + 1);
    if (path == NULL) {
        jclass type = (*env)->FindClass(env, "java/lang/IllegalStateException");
        if (type != NULL) {
            (*env)->ThrowNew(env, type, "could not allocate lifecycle fixture path");
        }
        return NULL;
    }
    (*env)->GetByteArrayRegion(env, utf8, 0, length, (jbyte *)path);
    if ((*env)->ExceptionCheck(env)) {
        free(path);
        return NULL;
    }
    path[length] = '\0';
    return path;
}

JNIEXPORT jint JNICALL Java_dev_gosplash_probe_Probe_runLifecycleNative(
    JNIEnv *env, jclass type, jbyteArray ready_path, jbyteArray governed_path) {
    (void)type;
    char *ready = copy_path(env, ready_path);
    if (ready == NULL) {
        return 1;
    }
    char *governed = copy_path(env, governed_path);
    if (governed == NULL) {
        free(ready);
        return 1;
    }
    char name[] = "splash-probe-lifecycle";
    char *arguments[] = {name, ready, governed, NULL};
    int status = splash_probe_lifecycle_main(3, arguments);
    free(governed);
    free(ready);
    return status;
}
