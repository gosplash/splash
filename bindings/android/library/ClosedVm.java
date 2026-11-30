package dev.gosplash.android;

import java.util.Objects;

/** Executes closed Splash VM v1 artifacts on Android. */
public final class ClosedVm {
    static {
        System.loadLibrary("splash_vm");
        System.loadLibrary("splash_android");
    }

    private ClosedVm() {}

    /** Runs an artifact with the VM defaults and a fresh invocation. */
    public static Result run(byte[] artifact) {
        return run(artifact, Limits.defaults(), false);
    }

    /**
     * Runs an artifact synchronously in a new VM instance. Keep the artifact bytes
     * unchanged until the call returns. The input must contain at least one byte
     * and at most 256 KiB.
     *
     * @param preCanceled whether to cancel the invocation before entering the VM
     * @throws IllegalArgumentException if the artifact is empty or exceeds 256 KiB
     * @throws IllegalStateException if the native bridge cannot complete the operation
     */
    public static Result run(byte[] artifact, Limits limits, boolean preCanceled) {
        Objects.requireNonNull(artifact, "artifact");
        Objects.requireNonNull(limits, "limits");
        Result result = runNative(
            artifact, limits.overrides, limits.instructions, limits.aggregateSlots,
            limits.frames, limits.outputBytes, preCanceled);
        if (result == null) {
            throw new IllegalStateException("native VM run returned no result");
        }
        return result;
    }

    private static native Result runNative(
        byte[] artifact, int overrides, long instructions, long aggregateSlots,
        long frames, long outputBytes, boolean preCanceled);

    /** Immutable per-run resource limits. An override of zero grants zero units. */
    public static final class Limits {
        // Match the override flags in closed_vm.c.
        private static final int INSTRUCTIONS = 1;
        private static final int AGGREGATE_SLOTS = 2;
        private static final int FRAMES = 4;
        private static final int OUTPUT_BYTES = 8;
        private static final Limits DEFAULTS = new Limits(0, 0, 0, 0, 0);

        private final int overrides;
        private final long instructions;
        private final long aggregateSlots;
        private final long frames;
        private final long outputBytes;

        private Limits(int overrides, long instructions, long aggregateSlots, long frames, long outputBytes) {
            this.overrides = overrides;
            this.instructions = instructions;
            this.aggregateSlots = aggregateSlots;
            this.frames = frames;
            this.outputBytes = outputBytes;
        }

        /** Uses the native VM defaults for every resource. */
        public static Limits defaults() {
            return DEFAULTS;
        }

        /** Sets the instruction limit using the unsigned 64-bit pattern of the argument. */
        public Limits withInstructions(long unsignedBits) {
            return new Limits(overrides | INSTRUCTIONS, unsignedBits, aggregateSlots, frames, outputBytes);
        }

        /** Sets the aggregate slot limit using the unsigned 64-bit pattern of the argument. */
        public Limits withAggregateSlots(long unsignedBits) {
            return new Limits(overrides | AGGREGATE_SLOTS, instructions, unsignedBits, frames, outputBytes);
        }

        /** Sets the frame limit. The argument must be nonnegative. */
        public Limits withFrames(long nonnegative) {
            if (nonnegative < 0) {
                throw new IllegalArgumentException("frame limit must be nonnegative");
            }
            return new Limits(overrides | FRAMES, instructions, aggregateSlots, nonnegative, outputBytes);
        }

        /** Sets the output byte limit. The argument must be nonnegative. */
        public Limits withOutputBytes(long nonnegative) {
            if (nonnegative < 0) {
                throw new IllegalArgumentException("output byte limit must be nonnegative");
            }
            return new Limits(overrides | OUTPUT_BYTES, instructions, aggregateSlots, frames, nonnegative);
        }
    }

    /** Immutable result with Java-owned copies of the VM output and diagnostic. */
    public static final class Result {
        private final int exitCode;
        private final byte[] output;
        private final byte[] diagnostic;

        // JNI creates both arrays for this result before disposing native storage.
        private Result(int exitCode, byte[] output, byte[] diagnostic) {
            this.exitCode = exitCode;
            this.output = output;
            this.diagnostic = diagnostic;
        }

        /** Returns zero on success and one on VM rejection, fault, or cancellation. */
        public int exitCode() {
            return exitCode;
        }

        /** Returns a copy of the output, including complete writes before a fault or cancellation. */
        public byte[] output() {
            return output.clone();
        }

        /** Returns a copy of the UTF-8 diagnostic bytes. Success has an empty diagnostic. */
        public byte[] diagnostic() {
            return diagnostic.clone();
        }
    }
}
