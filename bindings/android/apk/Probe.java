package dev.gosplash.probe;

import android.app.Activity;
import android.app.Instrumentation;
import android.os.Bundle;
import android.util.Base64;
import dev.gosplash.android.ClosedVm;
import java.io.DataInputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.math.BigInteger;
import java.nio.charset.StandardCharsets;

public final class Probe extends Instrumentation {
    // Match SPLASH_VM_V1_MAX_CLOSED_ARTIFACT_BYTES in splash_vm.h.
    private static final int MAX_ARTIFACT_BYTES = 256 * 1024;

    private Bundle arguments;

    private static native int runLifecycleNative(byte[] readyPath, byte[] governedPath);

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
            File fixtures = getTargetContext().getFilesDir();
            if (fixtures == null) {
                throw new IOException("missing app fixture directory");
            }
            if ("run".equals(mode)) {
                ClosedVm.Result result = run(fixtures);
                response.putString("splash_result", nonce + ":" + result.exitCode() + ":"
                    + Base64.encodeToString(result.output(), Base64.NO_WRAP) + ":"
                    + Base64.encodeToString(result.diagnostic(), Base64.NO_WRAP));
            } else {
                lifecycle(fixtures);
                response.putString("splash_result", nonce + ":0::");
            }
            status = Activity.RESULT_OK;
        } catch (Exception | LinkageError error) {
            response.putString("stream", "Splash probe failed (" + error + ")\n");
        }
        finish(status, response);
    }

    private ClosedVm.Result run(File fixtures) throws IOException {
        String instructions = arguments.getString("instructions");
        String aggregateSlots = arguments.getString("aggregate_slots");
        String frames = arguments.getString("frames");
        String outputBytes = arguments.getString("output_bytes");
        String canceled = arguments.getString("canceled");
        if (canceled != null && !"true".equals(canceled)) {
            throw new IllegalArgumentException("invalid canceled flag");
        }
        ClosedVm.Limits limits = ClosedVm.Limits.defaults();
        if (instructions != null) {
            limits = limits.withInstructions(parseLimit(instructions, "instructions"));
        }
        if (aggregateSlots != null) {
            limits = limits.withAggregateSlots(parseLimit(aggregateSlots, "aggregate_slots"));
        }
        if (frames != null) {
            limits = limits.withFrames(parseLimit(frames, "frames"));
        }
        if (outputBytes != null) {
            limits = limits.withOutputBytes(parseLimit(outputBytes, "output_bytes"));
        }
        return ClosedVm.run(readArtifact(new File(fixtures, "current.spb")), limits, canceled != null);
    }

    private static void lifecycle(File fixtures) throws IOException {
        byte[] readyPath = fixturePath(fixtures, "ready.spb");
        byte[] governedPath = fixturePath(fixtures, "governed.spb");
        System.loadLibrary("splash_vm");
        System.loadLibrary("splash_probe");
        if (runLifecycleNative(readyPath, governedPath) != 0) {
            throw new IllegalStateException("native lifecycle did not complete");
        }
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
