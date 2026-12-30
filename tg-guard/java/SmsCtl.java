import android.app.PendingIntent;
import android.database.Cursor;
import android.database.sqlite.SQLiteDatabase;
import android.location.Location;
import android.os.Binder;
import android.os.IBinder;
import android.os.IInterface;
import android.os.Parcel;
import android.os.RemoteException;
import android.telephony.SmsManager;

import java.io.File;
import java.lang.reflect.Field;
import java.lang.reflect.InvocationHandler;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;

/**
 * Lightweight root Binder & direct-SQLite helper for Android native SMS (Android 10-16).
 * Direct read-only SQLite access bypasses OEM SmsProvider OTP/VerificationCode hiding (e.g. ColorOS).
 *
 * Usage:
 *   SmsCtl default-sub
 *   SmsCtl max-id
 *   SmsCtl query <afterId>
 *   SmsCtl send <subId> <destAddr> <message> [callerPkg]
 */
public final class SmsCtl {
    private static final String[] DB_PATHS = new String[]{
            "/data/data/com.android.providers.telephony/databases/mmssms.db",
            "/data/user_de/0/com.android.providers.telephony/databases/mmssms.db"
    };
    private static final String BUGLE_DB_PATH = "/data/data/com.android.mms/databases/bugle_db";

    private static Object getISms() throws Exception {
        Class<?> sm = Class.forName("android.os.ServiceManager");
        IBinder binder = (IBinder) sm.getMethod("getService", String.class).invoke(null, "isms");
        if (binder == null) {
            throw new IllegalStateException("isms Binder service unavailable");
        }
        Class<?> stub = Class.forName("com.android.internal.telephony.ISms$Stub");
        Object isms = stub.getMethod("asInterface", IBinder.class).invoke(null, binder);
        if (isms == null) {
            throw new IllegalStateException("ISms.Stub.asInterface returned null");
        }
        return isms;
    }

    private static int getPreferredSubId(Object isms) {
        try {
            Method m = isms.getClass().getMethod("getPreferredSmsSubscription");
            Object res = m.invoke(isms);
            if (res instanceof Integer) {
                return (Integer) res;
            }
        } catch (Throwable ignored) {
        }
        return -1;
    }

    private static Method findMethod(Class<?> cls, String name, int paramCount) {
        for (Method m : cls.getMethods()) {
            if (name.equals(m.getName()) && m.getParameterTypes().length == paramCount) {
                return m;
            }
        }
        return null;
    }

    private static ArrayList<String> splitMessage(String text) {
        try {
            ArrayList<String> parts = SmsManager.getDefault().divideMessage(text);
            if (parts != null && !parts.isEmpty()) {
                return parts;
            }
        } catch (Throwable ignored) {
        }
        ArrayList<String> fallback = new ArrayList<>();
        fallback.add(text);
        return fallback;
    }

    private static void sendSingle(Object isms, int subId, String pkg, String dest, String text) throws Exception {
        Class<?> cls = isms.getClass();
        Method m10 = findMethod(cls, "sendTextForSubscriber", 10);
        if (m10 != null) {
            m10.invoke(isms, subId, pkg, null, dest, null, text, (PendingIntent) null, (PendingIntent) null, Boolean.TRUE, Long.valueOf(0L));
            return;
        }
        Method m9 = findMethod(cls, "sendTextForSubscriber", 9);
        if (m9 != null) {
            Class<?>[] pt = m9.getParameterTypes();
            if (pt[2] == String.class && pt[8] == boolean.class) {
                m9.invoke(isms, subId, pkg, null, dest, null, text, (PendingIntent) null, (PendingIntent) null, Boolean.TRUE);
            } else {
                m9.invoke(isms, subId, pkg, dest, null, text, (PendingIntent) null, (PendingIntent) null, Boolean.TRUE, Long.valueOf(0L));
            }
            return;
        }
        Method m8 = findMethod(cls, "sendTextForSubscriber", 8);
        if (m8 != null) {
            m8.invoke(isms, subId, pkg, dest, null, text, (PendingIntent) null, (PendingIntent) null, Boolean.TRUE);
            return;
        }
        throw new NoSuchMethodException("ISms.sendTextForSubscriber");
    }

    private static void sendMultipart(Object isms, int subId, String pkg, String dest, List<String> parts) throws Exception {
        Class<?> cls = isms.getClass();
        Method m10 = findMethod(cls, "sendMultipartTextForSubscriber", 10);
        if (m10 != null) {
            m10.invoke(isms, subId, pkg, null, dest, null, parts, (List<?>) null, (List<?>) null, Boolean.TRUE, Long.valueOf(0L));
            return;
        }
        Method m9 = findMethod(cls, "sendMultipartTextForSubscriber", 9);
        if (m9 != null) {
            Class<?>[] pt = m9.getParameterTypes();
            if (pt[2] == String.class && pt[8] == boolean.class) {
                m9.invoke(isms, subId, pkg, null, dest, null, parts, (List<?>) null, (List<?>) null, Boolean.TRUE);
            } else {
                m9.invoke(isms, subId, pkg, dest, null, parts, (List<?>) null, (List<?>) null, Boolean.TRUE, Long.valueOf(0L));
            }
            return;
        }
        Method m8 = findMethod(cls, "sendMultipartTextForSubscriber", 8);
        if (m8 != null) {
            m8.invoke(isms, subId, pkg, dest, null, parts, (List<?>) null, (List<?>) null, Boolean.TRUE);
            return;
        }
        throw new NoSuchMethodException("ISms.sendMultipartTextForSubscriber");
    }

    private static String pickActiveSmsDb() {
        String bestPath = null;
        long bestMaxId = -1;
        for (String p : DB_PATHS) {
            File f = new File(p);
            if (!f.exists() || !f.canRead()) {
                continue;
            }
            SQLiteDatabase db = null;
            Cursor c = null;
            try {
                db = SQLiteDatabase.openDatabase(p, null, SQLiteDatabase.OPEN_READONLY | SQLiteDatabase.NO_LOCALIZED_COLLATORS);
                c = db.rawQuery("SELECT COALESCE(MAX(_id), 0) FROM sms WHERE type = 1", null);
                long maxId = 0;
                if (c.moveToFirst()) {
                    maxId = c.getLong(0);
                }
                if (maxId > bestMaxId) {
                    bestMaxId = maxId;
                    bestPath = p;
                }
            } catch (Throwable ignored) {
            } finally {
                if (c != null) try { c.close(); } catch (Throwable ignored) {}
                if (db != null) try { db.close(); } catch (Throwable ignored) {}
            }
        }
        return bestPath;
    }

    private static String jsonEscape(String s) {
        if (s == null) return "";
        StringBuilder sb = new StringBuilder(s.length() + 16);
        for (int i = 0; i < s.length(); i++) {
            char ch = s.charAt(i);
            switch (ch) {
                case '"':  sb.append("\\\""); break;
                case '\\': sb.append("\\\\"); break;
                case '\b': sb.append("\\b"); break;
                case '\f': sb.append("\\f"); break;
                case '\n': sb.append("\\n"); break;
                case '\r': sb.append("\\r"); break;
                case '\t': sb.append("\\t"); break;
                default:
                    if (ch < 0x20) {
                        sb.append(String.format("\\u%04x", (int) ch));
                    } else {
                        sb.append(ch);
                    }
            }
        }
        return sb.toString();
    }

    private static void cmdMaxId() {
        String p = pickActiveSmsDb();
        if (p == null) {
            System.out.println("MAX_ID=0");
            return;
        }
        SQLiteDatabase db = null;
        Cursor c = null;
        try {
            db = SQLiteDatabase.openDatabase(p, null, SQLiteDatabase.OPEN_READONLY | SQLiteDatabase.NO_LOCALIZED_COLLATORS);
            c = db.rawQuery("SELECT COALESCE(MAX(_id), 0) FROM sms WHERE type = 1", null);
            long maxId = c.moveToFirst() ? c.getLong(0) : 0;
            System.out.println("MAX_ID=" + maxId);
        } finally {
            if (c != null) try { c.close(); } catch (Throwable ignored) {}
            if (db != null) try { db.close(); } catch (Throwable ignored) {}
        }
    }

    private static void cmdQuery(long afterId) {
        String p = pickActiveSmsDb();
        if (p == null) {
            System.out.println("[]");
            return;
        }
        SQLiteDatabase db = null;
        Cursor c = null;
        try {
            db = SQLiteDatabase.openDatabase(p, null, SQLiteDatabase.OPEN_READONLY | SQLiteDatabase.NO_LOCALIZED_COLLATORS);
            c = db.rawQuery(
                    "SELECT _id, COALESCE(address,''), COALESCE(date,0), COALESCE(date_sent,0), COALESCE(sub_id,-1), COALESCE(body,'') " +
                    "FROM sms WHERE type = 1 AND _id > ? ORDER BY _id ASC LIMIT 50",
                    new String[]{String.valueOf(afterId)}
            );
            StringBuilder sb = new StringBuilder("[");
            boolean first = true;
            while (c.moveToNext()) {
                if (!first) sb.append(',');
                first = false;
                sb.append("{\"id\":").append(c.getLong(0))
                  .append(",\"address\":\"").append(jsonEscape(c.getString(1))).append('"')
                  .append(",\"date_ms\":").append(c.getLong(2))
                  .append(",\"date_sent_ms\":").append(c.getLong(3))
                  .append(",\"sub_id\":").append(c.getInt(4))
                  .append(",\"body\":\"").append(jsonEscape(c.getString(5))).append("\"}");
            }
            sb.append(']');
            System.out.println(sb.toString());
        } finally {
            if (c != null) try { c.close(); } catch (Throwable ignored) {}
            if (db != null) try { db.close(); } catch (Throwable ignored) {}
        }
    }

    private static void cmdRcsMaxId() {
        File f = new File(BUGLE_DB_PATH);
        if (!f.exists() || !f.canRead()) {
            System.out.println("RCS_MAX_ID=0");
            return;
        }
        SQLiteDatabase db = null;
        Cursor c = null;
        try {
            db = SQLiteDatabase.openDatabase(BUGLE_DB_PATH, null, SQLiteDatabase.OPEN_READONLY | SQLiteDatabase.NO_LOCALIZED_COLLATORS);
            c = db.rawQuery(
                    "SELECT COALESCE(MAX(m._id), 0) FROM messages m " +
                    "JOIN custom_messages_ext ext ON ext.messages_id = m._id " +
                    "WHERE m.message_protocol != 0 AND m.message_status = 100 AND m.sender_id IS NOT NULL",
                    null
            );
            long maxId = c.moveToFirst() ? c.getLong(0) : 0;
            System.out.println("RCS_MAX_ID=" + maxId);
        } catch (Throwable ignored) {
            System.out.println("RCS_MAX_ID=0");
        } finally {
            if (c != null) try { c.close(); } catch (Throwable ignored) {}
            if (db != null) try { db.close(); } catch (Throwable ignored) {}
        }
    }

    private static void cmdRcsQuery(long afterId) {
        File f = new File(BUGLE_DB_PATH);
        if (!f.exists() || !f.canRead()) {
            System.out.println("[]");
            return;
        }
        SQLiteDatabase db = null;
        Cursor c = null;
        try {
            db = SQLiteDatabase.openDatabase(BUGLE_DB_PATH, null, SQLiteDatabase.OPEN_READONLY | SQLiteDatabase.NO_LOCALIZED_COLLATORS);
            c = db.rawQuery(
                    "SELECT m._id, " +
                    "COALESCE(sender.normalized_destination, sender.send_destination, sender.display_destination, ''), " +
                    "COALESCE(m.received_timestamp, m.sent_timestamp, 0), " +
                    "COALESCE(m.sent_timestamp, 0), " +
                    "COALESCE(selfp.sub_id, -1), " +
                    "COALESCE(ext.content, '') " +
                    "FROM messages m " +
                    "JOIN custom_messages_ext ext ON ext.messages_id = m._id " +
                    "LEFT JOIN participants sender ON sender._id = m.sender_id " +
                    "LEFT JOIN participants selfp ON selfp._id = m.self_id " +
                    "WHERE m.message_protocol != 0 " +
                    "AND m.message_status = 100 " +
                    "AND m.sender_id IS NOT NULL " +
                    "AND (m.self_id IS NULL OR m.sender_id != m.self_id) " +
                    "AND COALESCE(m.deleted_timestamp, 0) = 0 " +
                    "AND m._id > ? " +
                    "AND COALESCE(ext.content, '') != '' " +
                    "ORDER BY m._id ASC LIMIT 50",
                    new String[]{String.valueOf(afterId)}
            );
            StringBuilder sb = new StringBuilder("[");
            boolean first = true;
            while (c.moveToNext()) {
                if (!first) sb.append(',');
                first = false;
                sb.append("{\"id\":").append(c.getLong(0))
                  .append(",\"address\":\"").append(jsonEscape(c.getString(1))).append('"')
                  .append(",\"date_ms\":").append(c.getLong(2))
                  .append(",\"date_sent_ms\":").append(c.getLong(3))
                  .append(",\"sub_id\":").append(c.getInt(4))
                  .append(",\"body\":\"").append(jsonEscape(c.getString(5))).append('"')
                  .append(",\"is_rcs\":true}");
            }
            sb.append(']');
            System.out.println(sb.toString());
        } catch (Throwable ignored) {
            System.out.println("[]");
        } finally {
            if (c != null) try { c.close(); } catch (Throwable ignored) {}
            if (db != null) try { db.close(); } catch (Throwable ignored) {}
        }
    }

    private static final int TETHERING_WIFI = 0;
    private static final String LISTENER_DESCRIPTOR = "android.net.IIntResultListener";

    private static void invokeOptional(Object target, String name, Class<?>[] types, Object[] args) {
        try {
            target.getClass().getMethod(name, types).invoke(target, args);
        } catch (Throwable ignored) {
        }
    }

    private static void setFieldOptional(Object target, String name, Object val) {
        try {
            Field f = target.getClass().getDeclaredField(name);
            f.setAccessible(true);
            f.set(target, val);
        } catch (Throwable ignored) {
        }
    }

    private static void cmdStartHotspot(String callerPkg) throws Exception {
        Class<?> sm = Class.forName("android.os.ServiceManager");
        IBinder binder = (IBinder) sm.getMethod("getService", String.class).invoke(null, "tethering");
        if (binder == null) {
            throw new IllegalStateException("tethering service unavailable");
        }
        Class<?> stubCls = Class.forName("android.net.ITetheringConnector$Stub");
        Object connector = stubCls.getMethod("asInterface", IBinder.class).invoke(null, binder);
        if (connector == null) {
            throw new IllegalStateException("ITetheringConnector.asInterface returned null");
        }

        Object reqParcel;
        try {
            Class<?> builderCls = Class.forName("android.net.TetheringManager$TetheringRequest$Builder");
            Object builder = builderCls.getConstructor(int.class).newInstance(TETHERING_WIFI);
            invokeOptional(builder, "setShouldShowEntitlementUi", new Class<?>[]{boolean.class}, new Object[]{Boolean.FALSE});
            invokeOptional(builder, "setExemptFromEntitlementCheck", new Class<?>[]{boolean.class}, new Object[]{Boolean.TRUE});
            Object req = builderCls.getMethod("build").invoke(builder);
            try {
                reqParcel = req.getClass().getMethod("getParcel").invoke(req);
            } catch (NoSuchMethodException ignored) {
                Field f = req.getClass().getDeclaredField("mRequestParcel");
                f.setAccessible(true);
                reqParcel = f.get(req);
            }
        } catch (Throwable t) {
            Class<?> parcelCls = Class.forName("android.net.TetheringRequestParcel");
            Object parcel = parcelCls.getConstructor().newInstance();
            setFieldOptional(parcel, "tetheringType", TETHERING_WIFI);
            setFieldOptional(parcel, "showProvisioningUi", Boolean.FALSE);
            setFieldOptional(parcel, "exemptFromEntitlementCheck", Boolean.TRUE);
            setFieldOptional(parcel, "connectivityScope", 1);
            reqParcel = parcel;
        }

        final CountDownLatch latch = new CountDownLatch(1);
        final AtomicInteger resultCode = new AtomicInteger(-999);
        Class<?> listenerIfc = Class.forName(LISTENER_DESCRIPTOR);

        final Binder cbBinder = new Binder() {
            @Override
            protected boolean onTransact(int code, Parcel data, Parcel reply, int flags) throws RemoteException {
                if (code == IBinder.FIRST_CALL_TRANSACTION) {
                    data.enforceInterface(LISTENER_DESCRIPTOR);
                    resultCode.set(data.readInt());
                    latch.countDown();
                    return true;
                }
                return super.onTransact(code, data, reply, flags);
            }
        };

        Object listenerProxy = Proxy.newProxyInstance(
                listenerIfc.getClassLoader(),
                new Class<?>[]{listenerIfc},
                new InvocationHandler() {
                    @Override
                    public Object invoke(Object proxy, Method method, Object[] mArgs) {
                        String name = method.getName();
                        if ("asBinder".equals(name)) return cbBinder;
                        if ("onResult".equals(name) && mArgs != null && mArgs.length == 1 && mArgs[0] instanceof Integer) {
                            resultCode.set((Integer) mArgs[0]);
                            latch.countDown();
                            return null;
                        }
                        if ("toString".equals(name)) return "HotspotStartListener";
                        if ("hashCode".equals(name)) return System.identityHashCode(proxy);
                        if ("equals".equals(name)) return proxy == (mArgs != null && mArgs.length > 0 ? mArgs[0] : null);
                        return null;
                    }
                }
        );
        cbBinder.attachInterface((IInterface) listenerProxy, LISTENER_DESCRIPTOR);

        Method m4 = findMethod(connector.getClass(), "startTethering", 4);
        if (m4 != null) {
            m4.invoke(connector, reqParcel, callerPkg, null, listenerProxy);
        } else {
            Method m3 = findMethod(connector.getClass(), "startTethering", 3);
            if (m3 == null) throw new NoSuchMethodException("ITetheringConnector.startTethering");
            m3.invoke(connector, reqParcel, callerPkg, listenerProxy);
        }

        if (!latch.await(8, TimeUnit.SECONDS)) {
            throw new IllegalStateException("timeout waiting for hotspot start callback");
        }
        int rc = resultCode.get();
        System.out.println("HOTSPOT_START_RESULT=" + rc);
        System.exit(rc == 0 ? 0 : 10 + (rc & 0x7f));
    }

    private static void cmdLoc() throws Exception {
        Class<?> sm = Class.forName("android.os.ServiceManager");
        IBinder binder = (IBinder) sm.getMethod("getService", String.class).invoke(null, "location");
        if (binder == null) {
            System.out.println("[]");
            return;
        }
        Class<?> stubCls = Class.forName("android.location.ILocationManager$Stub");
        Object ilm = stubCls.getMethod("asInterface", IBinder.class).invoke(null, binder);
        if (ilm == null) {
            System.out.println("[]");
            return;
        }

        Object plainReq = null;
        Object bypassReq = null;
        try {
            Class<?> builderCls = Class.forName("android.location.LastLocationRequest$Builder");
            plainReq = builderCls.getMethod("build").invoke(builderCls.getConstructor().newInstance());
            Object b2 = builderCls.getConstructor().newInstance();
            invokeOptional(b2, "setLocationSettingsIgnored", new Class<?>[]{boolean.class}, new Object[]{Boolean.TRUE});
            invokeOptional(b2, "setBypass", new Class<?>[]{boolean.class}, new Object[]{Boolean.TRUE});
            bypassReq = builderCls.getMethod("build").invoke(b2);
        } catch (Throwable ignored) {
        }
        Object[] reqs = new Object[]{plainReq, bypassReq};

        String[] providers = new String[]{"gps", "fused", "network", "passive"};
        String[] pkgs = new String[]{"root", "android", "com.android.shell", "com.android.phone"};

        Method m4 = null;
        Method m3 = null;
        for (Method m : ilm.getClass().getMethods()) {
            if (!"getLastLocation".equals(m.getName())) continue;
            Class<?>[] pt = m.getParameterTypes();
            if (pt.length == 4 && pt[0] == String.class) {
                m4 = m;
            } else if (pt.length == 3 && pt[0] == String.class) {
                m3 = m;
            }
        }

        StringBuilder sb = new StringBuilder();
        sb.append('[');
        boolean first = true;
        String lastErr = "";
        for (String prov : providers) {
            Location loc = null;
            outer:
            for (Object req : reqs) {
                if (req == null) continue;
                for (String pkg : pkgs) {
                    try {
                        Object res = null;
                        if (m4 != null) {
                            res = m4.invoke(ilm, prov, req, pkg, null);
                        } else if (m3 != null) {
                            res = m3.invoke(ilm, prov, req, pkg);
                        }
                        if (res instanceof Location) {
                            loc = (Location) res;
                            break outer;
                        }
                    } catch (Throwable t) {
                        Throwable c = (t.getCause() != null) ? t.getCause() : t;
                        lastErr = pkg + ":" + c.getClass().getSimpleName() + ":" + c.getMessage();
                    }
                }
            }
            if (loc == null) continue;
            double lat = loc.getLatitude();
            double lon = loc.getLongitude();
            if (lat == 0.0 && lon == 0.0) continue;
            if (!first) sb.append(',');
            first = false;
            String pName = loc.getProvider();
            if (pName == null || pName.isEmpty()) pName = prov;
            sb.append("{\"provider\":\"").append(jsonEscape(pName))
              .append("\",\"lat\":").append(lat)
              .append(",\"lon\":").append(lon)
              .append(",\"acc\":").append(loc.getAccuracy())
              .append(",\"et_ns\":").append(loc.getElapsedRealtimeNanos())
              .append(",\"time_ms\":").append(loc.getTime())
              .append('}');
        }
        sb.append(']');
        if (first && !lastErr.isEmpty()) {
            System.err.println("LOC_DEBUG=" + lastErr);
        }
        System.out.println(sb.toString());
    }

    public static void main(String[] args) {
        if (args.length < 1) {
            System.err.println("Usage: SmsCtl default-sub | max-id | query <afterId> | start-hotspot [pkg] | loc | send <subId> <destAddr> <message> [callerPkg]");
            System.exit(2);
            return;
        }

        try {
            if ("loc".equals(args[0])) {
                cmdLoc();
                System.exit(0);
                return;
            }
            if ("start-hotspot".equals(args[0])) {
                String pkg = (args.length >= 2 && args[1] != null && !args[1].isEmpty()) ? args[1] : "com.android.shell";
                cmdStartHotspot(pkg);
                return;
            }
            if ("max-id".equals(args[0])) {
                cmdMaxId();
                System.exit(0);
                return;
            }
            if ("query".equals(args[0])) {
                long afterId = (args.length >= 2) ? Long.parseLong(args[1]) : 0L;
                cmdQuery(afterId);
                System.exit(0);
                return;
            }
            if ("rcs-max-id".equals(args[0])) {
                cmdRcsMaxId();
                System.exit(0);
                return;
            }
            if ("rcs-query".equals(args[0])) {
                long afterId = (args.length >= 2) ? Long.parseLong(args[1]) : 0L;
                cmdRcsQuery(afterId);
                System.exit(0);
                return;
            }

            Object isms = getISms();
            if ("default-sub".equals(args[0])) {
                int subId = getPreferredSubId(isms);
                System.out.println("DEFAULT_SUB_ID=" + subId);
                System.exit(subId > 0 ? 0 : 1);
                return;
            }

            if (!"send".equals(args[0]) || args.length < 4) {
                System.err.println("Usage: SmsCtl send <subId> <destAddr> <message> [callerPkg]");
                System.exit(2);
                return;
            }

            int subId = Integer.parseInt(args[1]);
            if (subId <= 0) {
                subId = getPreferredSubId(isms);
            }
            if (subId <= 0) {
                System.err.println("ERROR: no active SMS subscription found");
                System.exit(3);
                return;
            }

            String dest = args[2];
            String text = args[3];
            String[] pkgCandidates = (args.length >= 5 && args[4] != null && !args[4].isEmpty())
                    ? new String[]{args[4]}
                    : new String[]{"com.android.shell", "com.android.phone", "com.android.mms"};

            ArrayList<String> parts = splitMessage(text);
            Throwable lastErr = null;
            for (String pkg : pkgCandidates) {
                try {
                    if (parts.size() <= 1) {
                        sendSingle(isms, subId, pkg, dest, text);
                    } else {
                        sendMultipart(isms, subId, pkg, dest, parts);
                    }
                    System.out.println("SMS_SUBMITTED=ok sub_id=" + subId + " parts=" + parts.size() + " pkg=" + (pkg == null ? "null" : pkg));
                    System.exit(0);
                    return;
                } catch (Throwable t) {
                    Throwable cause = (t.getCause() != null) ? t.getCause() : t;
                    lastErr = cause;
                    String msg = String.valueOf(cause.getMessage());
                    if (!(cause instanceof SecurityException) && !msg.contains("does not belong to")) {
                        throw cause;
                    }
                }
            }
            if (lastErr != null) {
                throw lastErr;
            }
        } catch (Throwable t) {
            Throwable cause = (t.getCause() != null) ? t.getCause() : t;
            System.err.println("ERROR: " + cause.getClass().getSimpleName() + ": " + cause.getMessage());
            System.exit(1);
        }
    }
}
