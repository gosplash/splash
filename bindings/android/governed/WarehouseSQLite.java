package dev.gosplash.governed;

import android.database.Cursor;
import android.database.sqlite.SQLiteDatabase;
import android.database.sqlite.SQLiteStatement;
import java.io.File;
import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.Arrays;
import java.util.LinkedHashMap;
import java.util.Map;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

/** Test adapter for the Python-provisioned durable Warehouse ledger. */
final class WarehouseSQLite {
    private static final byte[] MAGIC = "splash-durable-reservation-batch-v1\0".getBytes(StandardCharsets.US_ASCII);
    private static final byte[] ROLE = "commit".getBytes(StandardCharsets.US_ASCII);
    private static final byte[] OPERATION = "inventory.reserve_batch".getBytes(StandardCharsets.US_ASCII);
    private static final int DIGEST_BYTES = 32;
    private static final int MAX_BINDING_BYTES = 64 * 1024;
    private static final int MAX_IDENTITY_BYTES = 1024;
    private static final int MAX_SCOPE = 32;

    private static final long COMMITTED = 1;
    private static final long REJECTED = 2;
    private static final long CONSUMED = 1;
    private static final long INSUFFICIENT_STOCK = 1;
    private static final long QUANTITY_OVERFLOW = 2;
    private static final long RECEIPT_EXHAUSTED = 3;

    private WarehouseSQLite() {}

    private static native long[] realtime();

    static long[] reserve(File database, byte[] binding, byte[] requestDigest, byte[] issuer, byte[] issuanceId,
                          long[] lines, long expiresSeconds, int expiresNanos)
            throws NoSuchAlgorithmException, JSONException {
        verifyBinding(binding, requestDigest, issuer, issuanceId, lines, expiresSeconds, expiresNanos);
        int flags = SQLiteDatabase.OPEN_READWRITE | SQLiteDatabase.NO_LOCALIZED_COLLATORS;
        try (SQLiteDatabase db = SQLiteDatabase.openDatabase(database.getPath(), null, flags)) {
            db.disableWriteAheadLogging();
            db.setForeignKeyConstraintsEnabled(true);
            try (Cursor journal = db.rawQuery("PRAGMA journal_mode = DELETE", null)) {
                if (!journal.moveToFirst() || !"delete".equalsIgnoreCase(journal.getString(0))) {
                    throw new IllegalStateException("Warehouse store requires a single rollback-journal database");
                }
            }
            db.execSQL("PRAGMA synchronous = FULL");
            try (SQLiteStatement sync = db.compileStatement("PRAGMA synchronous")) {
                if (sync.simpleQueryForLong() != 2) {
                    throw new IllegalStateException("Warehouse store requires synchronous FULL");
                }
            }

            db.beginTransactionNonExclusive();
            try {
                long[] result = new long[4];
                if (available(db, binding, issuer, issuanceId) && beforeExpiry(expiresSeconds, expiresNanos)) {
                    result = decide(db, issuer, issuanceId, lines);
                }
                db.setTransactionSuccessful();
                return result;
            } finally {
                db.endTransaction();
            }
        }
    }

    private static void verifyBinding(byte[] binding, byte[] requestDigest, byte[] issuer, byte[] issuanceId,
                                      long[] lines, long expiresSeconds, int expiresNanos)
            throws NoSuchAlgorithmException {
        if (binding == null || binding.length > MAX_BINDING_BYTES || requestDigest == null
                || requestDigest.length != DIGEST_BYTES
                || !MessageDigest.isEqual(MessageDigest.getInstance("SHA-256").digest(binding), requestDigest)
                || lines == null || lines.length != 4 || expiresNanos < 0 || expiresNanos >= 1_000_000_000) {
            throw new IllegalArgumentException("invalid callback request binding");
        }
        ByteBuffer data = ByteBuffer.wrap(binding);
        requireBytes(data, MAGIC);
        requireText(data, issuer);
        requireText(data, issuanceId);
        data.position(data.position() + DIGEST_BYTES); // Raw hosted receipt digest.
        requireText(data, ROLE);
        data.position(data.position() + DIGEST_BYTES); // Raw admitted artifact digest.
        requireText(data, OPERATION);
        if (data.getLong() != 1 || data.getLong() != 2) {
            throw new IllegalArgumentException("unexpected Warehouse operation version or line count");
        }
        for (long number : lines) {
            if (number <= 0 || data.getLong() != number) {
                throw new IllegalArgumentException("callback order differs from the checked binding");
            }
        }
        long count = data.getLong();
        if (count < 1 || count > MAX_SCOPE) {
            throw new IllegalArgumentException("callback scope is outside the Warehouse ABI limit");
        }
        long previous = 0;
        boolean first = false;
        boolean second = false;
        for (int i = 0; i < count; i++) {
            long sku = data.getLong();
            if (sku <= previous) {
                throw new IllegalArgumentException("callback scope must be sorted and distinct");
            }
            previous = sku;
            first |= sku == lines[0];
            second |= sku == lines[2];
        }
        skipIdentity(data); // Principal.
        skipIdentity(data); // Invocation.
        if (!first || !second || data.getLong() != expiresSeconds || data.getLong() != expiresNanos || data.hasRemaining()) {
            throw new IllegalArgumentException("callback scope or expiry differs from the checked binding");
        }
    }

    private static void requireText(ByteBuffer data, byte[] expected) {
        if (expected == null || expected.length == 0 || expected.length > MAX_IDENTITY_BYTES
                || data.getLong() != expected.length) {
            throw new IllegalArgumentException("invalid text in callback binding");
        }
        requireBytes(data, expected);
    }

    private static void requireBytes(ByteBuffer data, byte[] expected) {
        byte[] actual = new byte[expected.length];
        data.get(actual);
        if (!Arrays.equals(actual, expected)) {
            throw new IllegalArgumentException("callback bytes differ from the checked binding");
        }
    }

    private static void skipIdentity(ByteBuffer data) {
        long length = data.getLong();
        if (length < 1 || length > MAX_IDENTITY_BYTES || length > data.remaining()) {
            throw new IllegalArgumentException("invalid identity in callback binding");
        }
        data.position(data.position() + (int) length);
    }

    private static boolean available(SQLiteDatabase db, byte[] binding, byte[] issuer, byte[] issuanceId) {
        // rawQuery accepts text arguments. Match exact UTF-8 bytes using ASCII hex.
        try (Cursor cursor = db.rawQuery(
                "SELECT i.binding, d.outcome FROM issuances i LEFT JOIN decisions d USING (issuer, issuance_id) "
                + "WHERE hex(CAST(i.issuer AS BLOB)) = ? AND hex(CAST(i.issuance_id AS BLOB)) = ?",
                new String[]{hex(issuer), hex(issuanceId)})) {
            return cursor.moveToFirst() && cursor.isNull(1) && Arrays.equals(cursor.getBlob(0), binding);
        }
    }

    private static String hex(byte[] bytes) {
        String digits = "0123456789ABCDEF";
        StringBuilder result = new StringBuilder(bytes.length * 2);
        for (byte value : bytes) {
            result.append(digits.charAt((value & 0xFF) >>> 4)).append(digits.charAt(value & 0x0F));
        }
        return result.toString();
    }

    private static boolean beforeExpiry(long expiresSeconds, int expiresNanos) {
        long[] now = realtime();
        if (now == null || now.length != 2 || now[1] < 0 || now[1] >= 1_000_000_000) {
            throw new IllegalStateException("Warehouse store could not read the realtime clock");
        }
        return now[0] < expiresSeconds || (now[0] == expiresSeconds && now[1] < expiresNanos);
    }

    private static long[] decide(SQLiteDatabase db, byte[] issuer, byte[] issuanceId, long[] lines) throws JSONException {
        Map<Long, Long> totals = new LinkedHashMap<>();
        for (int i = 0; i + 1 < lines.length; i += 2) {
            long sku = lines[i];
            long quantity = lines[i + 1];
            Long previous = totals.get(sku);
            if (previous != null && Long.MAX_VALUE - previous < quantity) {
                return reject(db, issuer, issuanceId, "quantity_overflow", QUANTITY_OVERFLOW);
            }
            totals.put(sku, previous == null ? quantity : previous + quantity);
        }
        for (Map.Entry<Long, Long> row : totals.entrySet()) {
            try (Cursor stock = db.rawQuery("SELECT quantity FROM stock WHERE sku = ?",
                                           new String[]{Long.toString(row.getKey())})) {
                if (!stock.moveToFirst() || stock.getLong(0) < row.getValue()) {
                    return reject(db, issuer, issuanceId, "insufficient_stock", INSUFFICIENT_STOCK);
                }
            }
        }
        long lastReceipt;
        try (SQLiteStatement sequence = db.compileStatement("SELECT COALESCE(MAX(receipt_id), 0) FROM decisions")) {
            lastReceipt = sequence.simpleQueryForLong();
        }
        if (lastReceipt == Long.MAX_VALUE) {
            return reject(db, issuer, issuanceId, "receipt_exhausted", RECEIPT_EXHAUSTED);
        }
        try (SQLiteStatement update = db.compileStatement("UPDATE stock SET quantity = quantity - ? WHERE sku = ?")) {
            for (Map.Entry<Long, Long> row : totals.entrySet()) {
                update.bindLong(1, row.getValue());
                update.bindLong(2, row.getKey());
                if (update.executeUpdateDelete() != 1) {
                    throw new IllegalStateException("Warehouse stock changed during its transaction");
                }
            }
        }
        JSONArray receiptLines = new JSONArray();
        for (int i = 0; i + 1 < lines.length; i += 2) {
            receiptLines.put(new JSONObject().put("sku", lines[i]).put("quantity", lines[i + 1]));
        }
        long receipt = lastReceipt + 1;
        recordDecision(db, issuer, issuanceId, "committed", receipt, receiptLines.toString());
        return new long[]{COMMITTED, CONSUMED, 0, receipt};
    }

    private static long[] reject(SQLiteDatabase db, byte[] issuer, byte[] issuanceId, String outcome, long rejection) {
        recordDecision(db, issuer, issuanceId, outcome, 0, null);
        return new long[]{REJECTED, CONSUMED, rejection, 0};
    }

    private static void recordDecision(SQLiteDatabase db, byte[] issuer, byte[] issuanceId, String outcome,
                                       long receipt, String receiptLines) {
        try (SQLiteStatement statement = db.compileStatement(
                "INSERT INTO decisions (issuer, issuance_id, outcome, receipt_id, receipt_lines) "
                + "VALUES (CAST(? AS TEXT), CAST(? AS TEXT), ?, ?, ?)")) {
            statement.bindBlob(1, issuer);
            statement.bindBlob(2, issuanceId);
            statement.bindString(3, outcome);
            if (receiptLines == null) {
                statement.bindNull(4);
                statement.bindNull(5);
            } else {
                statement.bindLong(4, receipt);
                statement.bindString(5, receiptLines);
            }
            statement.executeInsert();
        }
    }
}
