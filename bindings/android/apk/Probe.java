package dev.gosplash.probe;

import android.app.Activity;
import android.app.Instrumentation;
import android.os.Bundle;
import android.util.Base64;
import java.io.DataInputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.math.BigInteger;
import java.nio.charset.StandardCharsets;

public final class Probe extends Instrumentation {
    // Match SPLASH_VM_V1_MAX_CLOSED_ARTIFACT_BYTES in splash_vm.h.
    private static final int MAX_ARTIFACT_BYTES = 256 * 1024;
    private static final int INSTRUCTIONS = 1;
    private static final int AGGREGATE_SLOTS = 2;
    private static final int OUTPUT_BYTES = 4;

    private Bundle arguments;

    private static final class Result {
        final int exit;
        final byte[] output;
        final byte[] diagnostic;

        Result(int exit, byte[] output, byte[] diagnostic) {
            this.exit = exit;
            this.output = output;
            this.diagnostic = diagnostic;
        }
    }

    private static native Result runNative(
        byte[] artifact, int overrides, long instructions, long aggregateSlots,
        long outputBytes, boolean canceled);

    private static native int lifecycleNative(byte[] readyPath, byte[] governedPath);

    @Override
    public void onCreate(Bundle arguments) {
        super.onCreate(arguments);
        this.arguments = arguments == null ? new Bundle() : arguments;
        start();
    }

    @Override
    public void onStart() {
        Bundle response = new Bundle();
        int status = Activity.RESULT_CANCELED;
        try {
            String nonce = arguments.getString("nonce");
            if (nonce == null || !nonce.matches("[0-9a-f]{32}")) {
                throw new IllegalArgumentException("invalid nonce");
            }
            String mode = arguments.getString("mode");
            if (!"run".equals(mode) && !"lifecycle".equals(mode)) {
                throw new IllegalArgumentException("invalid mode");
            }
            System.loadLibrary("splash_vm");
            System.loadLibrary("splash_probe");
            File fixtures = getTargetContext().getFilesDir();
            if (fixtures == null) {
                throw new IOException("missing app fixture directory");
            }
            Result result = "run".equals(mode) ? run(fixtures) : lifecycle(fixtures);
            response.putString("splash_result", nonce + ":" + result.exit + ":"
                + Base64.encodeToString(result.output, Base64.NO_WRAP) + ":"
                + Base64.encodeToString(result.diagnostic, Base64.NO_WRAP));
            status = Activity.RESULT_OK;
        } catch (Exception | LinkageError error) {
            response.putString("stream", "Splash probe failed (" + error + ")\n");
        }
        finish(status, response);
    }

    private Result run(File fixtures) throws IOException {
        String instructions = arguments.getString("instructions");
        String aggregateSlots = arguments.getString("aggregate_slots");
        String outputBytes = arguments.getString("output_bytes");
        String canceled = arguments.getString("canceled");
        if (canceled != null && !"true".equals(canceled)) {
            throw new IllegalArgumentException("invalid canceled flag");
        }
        int overrides = (instructions == null ? 0 : INSTRUCTIONS)
            | (aggregateSlots == null ? 0 : AGGREGATE_SLOTS)
            | (outputBytes == null ? 0 : OUTPUT_BYTES);
        long instructionLimit = parseLimit(instructions, "instructions");
        long aggregateLimit = parseLimit(aggregateSlots, "aggregate_slots");
        long outputLimit = parseLimit(outputBytes, "output_bytes");
        Result result = runNative(
            readArtifact(new File(fixtures, "current.spb")), overrides,
            instructionLimit, aggregateLimit, outputLimit, canceled != null);
        if (result == null) {
            throw new IllegalStateException("native VM run returned no result");
        }
        return result;
    }

    private static Result lifecycle(File fixtures) throws IOException {
        byte[] readyPath = fixturePath(fixtures, "ready.spb");
        byte[] governedPath = fixturePath(fixtures, "governed.spb");
        if (lifecycleNative(readyPath, governedPath) != 0) {
            throw new IllegalStateException("native lifecycle did not complete");
        }
        return new Result(0, new byte[0], new byte[0]);
    }

    private static byte[] fixturePath(File fixtures, String name) throws IOException {
        File file = new File(fixtures, name);
        if (!file.isFile()) {
            throw new IOException("missing fixture " + name);
        }
        checkArtifactSize(file);
        return file.getAbsolutePath().getBytes(StandardCharsets.UTF_8);
    }

    private static byte[] readArtifact(File file) throws IOException {
        try (DataInputStream input = new DataInputStream(new FileInputStream(file))) {
            byte[] artifact = new byte[checkArtifactSize(file)];
            input.readFully(artifact);
            if (input.read() != -1) {
                throw new IOException("artifact grew while reading");
            }
            return artifact;
        }
    }

    private static int checkArtifactSize(File file) throws IOException {
        long size = file.length();
        if (size <= 0 || size > MAX_ARTIFACT_BYTES) {
            throw new IOException("artifact size is outside the closed ABI limit for " + file.getName());
        }
        return (int) size;
    }

    private static long parseLimit(String value, String name) {
        if (value == null) {
            return 0;
        }
        if (!value.matches("[0-9]+")) {
            throw new IllegalArgumentException("invalid " + name);
        }
        BigInteger limit = new BigInteger(value);
        if (limit.bitLength() > 64) {
            throw new IllegalArgumentException("unsigned limit out of range for " + name);
        }
        return limit.longValue();
    }
}
