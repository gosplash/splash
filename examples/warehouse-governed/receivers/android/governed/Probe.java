package dev.gosplash.governed;

import android.app.Activity;
import android.app.Instrumentation;
import android.os.Bundle;
import android.os.Process;
import android.util.Base64;
import java.io.DataInputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.CharBuffer;
import java.nio.charset.CharacterCodingException;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

public final class Probe extends Instrumentation {
    private static final int MAX_ENVELOPE_BYTES = 1024 * 1024;
    private static final int MAX_INVOCATION_BYTES = 64 * 1024;
    private static final int MAX_DATABASE_BYTES = 16 * 1024 * 1024;
    private static final int MAX_IDENTITY_BYTES = 1024;
    private static final int MAX_SCOPE = 32;
    private static final int FAULT_CODE_BYTES = 96;

    private Bundle arguments;
    private File database;
    private byte[] expectedDigest;

    private native long[] invoke(byte[] envelope, byte[] pin, byte[] issuedReceipt, byte[] artifact, byte[][] identities,
                                 long[] grantScope, long[] issueScope, long[] order, long[] issueOrder,
                                 long expiresSeconds, int expiresNanos, int mode, byte[] faultOut);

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
            String fixture = arguments.getString("fixture");
            if (!"normal".equals(fixture) && !"shortage".equals(fixture)
                    && !"lost".equals(fixture) && !"post-fault".equals(fixture)) {
                throw new IllegalArgumentException("invalid fixture");
            }
            String mode = arguments.getString("mode");
            int nativeMode = modeCode(mode);
            File files = getTargetContext().getFilesDir();
            if (files == null) {
                throw new IOException("missing app fixture directory");
            }
            File directory = fixtureChild(files.getCanonicalFile(), fixture);
            byte[] output = new JSONObject().put("nonce", nonce).put("fixture", fixture).put("mode", mode)
                .put("pid", Process.myPid()).put("result", run(directory, nativeMode))
                .toString().getBytes(StandardCharsets.UTF_8);
            response.putString("splash_result", nonce + ":0:" + Base64.encodeToString(output, Base64.NO_WRAP) + ":");
            status = Activity.RESULT_OK;
        } catch (Exception | LinkageError error) {
            response.putString("stream", "Splash Warehouse probe failed (" + error + ")\n");
        }
        finish(status, response);
    }

    private JSONObject run(File directory, int mode) throws Exception {
        byte[] envelope = readFile(fixtureChild(directory, "envelope.json"), MAX_ENVELOPE_BYTES);
        byte[] invocation = readFile(fixtureChild(directory, "invocation.json"), MAX_INVOCATION_BYTES);
        database = fixtureChild(directory, "stock.sqlite");
        checkSize(database, MAX_DATABASE_BYTES);

        JSONObject input = new JSONObject(decodeUTF8(invocation, invocation.length));
        JSONObject grant = input.getJSONObject("grant");
        JSONObject issue = input.getJSONObject("issued");
        JSONObject target = issue.getJSONObject("target");
        JSONObject authorization = issue.getJSONObject("authorization");
        JSONObject operation = authorization.getJSONObject("operation");
        if (!"commit".equals(grant.get("role")) || !"commit".equals(target.get("role"))
                || !"inventory.reserve_batch".equals(operation.get("name"))
                || integer(operation.get("version")) != 1) {
            throw new IllegalArgumentException("invalid issued Warehouse operation or role");
        }
        long expiresSeconds = integer(authorization.get("expiresUnixSeconds"));
        long nanos = integer(authorization.get("expiresNanoseconds"));
        if (nanos < 0 || nanos >= 1_000_000_000) {
            throw new IllegalArgumentException("invalid issuance nanoseconds");
        }
        byte[][] identities = {
            identity(grant.get("principal")), identity(grant.get("invocation")),
            identity(issue.get("issuer")), identity(issue.get("issuanceId")),
            identity(authorization.get("principal")), identity(authorization.get("invocation")),
        };
        byte[] pin = digest(input.get("receiptPin"));
        byte[] issuedReceipt = digest(target.get("receiptSha256"));
        byte[] artifact = digest(target.get("artifactSha256"));
        expectedDigest = digest(input.get("expectedDigest"));
        long[] grantScope = scope(grant.getJSONArray("scope"));
        long[] issuedScope = scope(authorization.getJSONArray("scope"));
        long[] order = order(input.getJSONArray("order"));
        long[] issuedOrder = order(authorization.getJSONArray("lines"));
        byte[] fault = new byte[FAULT_CODE_BYTES];

        System.loadLibrary("splash_warehouse");
        System.loadLibrary("splash_warehouse_probe");
        long[] result = invoke(envelope, pin, issuedReceipt, artifact, identities, grantScope, issuedScope,
                               order, issuedOrder, expiresSeconds, (int) nanos, mode, fault);
        if (result == null || result.length != 10) {
            throw new IllegalStateException("native Warehouse result must contain ten fields");
        }
        int codeLength = 0;
        while (codeLength < fault.length && fault[codeLength] != 0) {
            codeLength++;
        }
        if (codeLength == fault.length) {
            throw new IllegalStateException("native Warehouse fault code is unterminated");
        }
        JSONArray lines = new JSONArray().put(new JSONArray().put(result[6]).put(result[7]))
            .put(new JSONArray().put(result[8]).put(result[9]));
        return new JSONObject().put("status", result[0]).put("state", result[1]).put("consumption", result[2])
            .put("rejection", result[3]).put("receipt", result[4]).put("callbackCount", result[5])
            .put("code", decodeUTF8(fault, codeLength)).put("lines", lines);
    }

    // The native bridge calls this on the same synchronous invocation.
    private long[] reserve(byte[] binding, byte[] requestDigest, byte[] issuer, byte[] issuanceId,
                           long[] orderedLines, long expiresSeconds, int expiresNanos) throws Exception {
        if (requestDigest == null || !MessageDigest.isEqual(expectedDigest, requestDigest)) {
            throw new IllegalArgumentException("unexpected request binding digest");
        }
        return WarehouseSQLite.reserve(database, binding, requestDigest, issuer, issuanceId,
                                       orderedLines, expiresSeconds, expiresNanos);
    }

    private static int modeCode(String mode) {
        if (mode != null) {
            switch (mode) {
            case "commit": return 0;
            case "wrong-pin": return 1;
            case "lost": return 2;
            case "post-fault": return 3;
            default: break;
            }
        }
        throw new IllegalArgumentException("invalid mode");
    }

    private static File fixtureChild(File directory, String name) throws IOException {
        File child = new File(directory, name);
        if (!child.equals(child.getCanonicalFile())) {
            throw new IOException("fixture must remain in the private app directory");
        }
        return child;
    }

    private static int checkSize(File file, int limit) throws IOException {
        long size = file.length();
        if (!file.isFile() || size <= 0 || size > limit) {
            throw new IOException("missing or oversized " + file.getName());
        }
        return (int) size;
    }

    private static byte[] readFile(File file, int limit) throws IOException {
        byte[] content = new byte[checkSize(file, limit)];
        try (DataInputStream input = new DataInputStream(new FileInputStream(file))) {
            input.readFully(content);
            if (input.read() != -1) {
                throw new IOException("fixture grew while reading " + file.getName());
            }
        }
        return content;
    }

    private static String decodeUTF8(byte[] bytes, int length) throws CharacterCodingException {
        return StandardCharsets.UTF_8.newDecoder().decode(ByteBuffer.wrap(bytes, 0, length)).toString();
    }

    private static byte[] identity(Object value) throws CharacterCodingException {
        if (!(value instanceof String)) {
            throw new IllegalArgumentException("identity must be a UTF-8 string");
        }
        ByteBuffer encoded = StandardCharsets.UTF_8.newEncoder().encode(CharBuffer.wrap((String) value));
        if (encoded.remaining() == 0 || encoded.remaining() > MAX_IDENTITY_BYTES) {
            throw new IllegalArgumentException("identity size is outside the Warehouse ABI limit");
        }
        byte[] result = new byte[encoded.remaining()];
        encoded.get(result);
        return result;
    }

    private static byte[] digest(Object value) {
        if (!(value instanceof String) || !((String) value).matches("[0-9a-f]{64}")) {
            throw new IllegalArgumentException("expected a lowercase SHA-256 digest");
        }
        String text = (String) value;
        byte[] bytes = new byte[32];
        for (int i = 0; i < bytes.length; i++) {
            bytes[i] = (byte) (Character.digit(text.charAt(2 * i), 16) * 16 + Character.digit(text.charAt(2 * i + 1), 16));
        }
        return bytes;
    }

    private static long integer(Object value) {
        if (!(value instanceof Integer) && !(value instanceof Long)) {
            throw new IllegalArgumentException("expected an exact 64-bit integer");
        }
        return ((Number) value).longValue();
    }

    private static long[] scope(JSONArray skus) throws JSONException {
        if (skus.length() == 0 || skus.length() > MAX_SCOPE) {
            throw new IllegalArgumentException("scope size is outside the Warehouse ABI limit");
        }
        long[] values = new long[skus.length()];
        for (int i = 0; i < values.length; i++) {
            values[i] = integer(skus.get(i));
        }
        return values;
    }

    private static long[] order(JSONArray lines) throws JSONException {
        if (lines.length() != 2) {
            throw new IllegalArgumentException("Warehouse order requires two lines");
        }
        long[] values = new long[4];
        for (int i = 0; i < lines.length(); i++) {
            JSONObject line = lines.getJSONObject(i);
            values[2 * i] = integer(line.get("sku"));
            values[2 * i + 1] = integer(line.get("quantity"));
        }
        return values;
    }
}
