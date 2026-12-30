import android.os.Binder;
import android.os.IBinder;
import android.os.IInterface;
import android.os.Parcel;
import android.os.RemoteException;

import java.lang.reflect.Field;
import java.lang.reflect.InvocationHandler;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;

/**
 * Lightweight root Binder caller for Android native Ethernet Tethering (Android 11-16).
 * Invoked via: CLASSPATH=/path/to/eth_tether.dex app_process /system/bin EthTetherCtl start|stop [callerPkg]
 */
public final class EthTetherCtl {
    private static final int TETHERING_ETHERNET = 5;
    private static final String LISTENER_DESCRIPTOR = "android.net.IIntResultListener";

    private static void invokeOptional(Object target, String name, Class<?>[] types, Object[] args) {
        try {
            Method m = target.getClass().getMethod(name, types);
            m.invoke(target, args);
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

    private static Method findMethod(Class<?> cls, String name, int paramCount) {
        for (Method m : cls.getMethods()) {
            if (name.equals(m.getName()) && m.getParameterTypes().length == paramCount) {
                return m;
            }
        }
        return null;
    }

    private static Object buildEthernetRequest() throws Exception {
        try {
            Class<?> builderCls = Class.forName("android.net.TetheringManager$TetheringRequest$Builder");
            Object builder = builderCls.getConstructor(int.class).newInstance(TETHERING_ETHERNET);
            invokeOptional(builder, "setShouldShowEntitlementUi", new Class<?>[]{boolean.class}, new Object[]{Boolean.FALSE});
            invokeOptional(builder, "setExemptFromEntitlementCheck", new Class<?>[]{boolean.class}, new Object[]{Boolean.TRUE});
            Object req = builderCls.getMethod("build").invoke(builder);
            try {
                return req.getClass().getMethod("getParcel").invoke(req);
            } catch (NoSuchMethodException ignored) {
                Field f = req.getClass().getDeclaredField("mRequestParcel");
                f.setAccessible(true);
                return f.get(req);
            }
        } catch (Throwable t) {
            Class<?> parcelCls = Class.forName("android.net.TetheringRequestParcel");
            Object parcel = parcelCls.getConstructor().newInstance();
            setFieldOptional(parcel, "tetheringType", TETHERING_ETHERNET);
            setFieldOptional(parcel, "showProvisioningUi", Boolean.FALSE);
            setFieldOptional(parcel, "exemptFromEntitlementCheck", Boolean.TRUE);
            setFieldOptional(parcel, "connectivityScope", 1); // CONNECTIVITY_SCOPE_GLOBAL
            return parcel;
        }
    }

    public static void main(String[] args) {
        if (args.length < 1 || (!"start".equals(args[0]) && !"stop".equals(args[0]))) {
            System.err.println("Usage: EthTetherCtl <start|stop> [callerPkg]");
            System.exit(2);
            return;
        }

        String action = args[0];
        String callerPkg = (args.length >= 2 && args[1] != null && !args[1].isEmpty())
                ? args[1]
                : "com.android.shell";

        try {
            Class<?> sm = Class.forName("android.os.ServiceManager");
            IBinder binder = (IBinder) sm.getMethod("getService", String.class).invoke(null, "tethering");
            if (binder == null) {
                System.err.println("ERROR: tethering service unavailable");
                System.exit(3);
                return;
            }

            Class<?> stubCls = Class.forName("android.net.ITetheringConnector$Stub");
            Object connector = stubCls.getMethod("asInterface", IBinder.class).invoke(null, binder);
            if (connector == null) {
                System.err.println("ERROR: ITetheringConnector.asInterface returned null");
                System.exit(4);
                return;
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
                            if ("asBinder".equals(name)) {
                                return cbBinder;
                            }
                            if ("onResult".equals(name) && mArgs != null && mArgs.length == 1 && mArgs[0] instanceof Integer) {
                                resultCode.set((Integer) mArgs[0]);
                                latch.countDown();
                                return null;
                            }
                            if ("toString".equals(name)) return "EthTetherCtlListener";
                            if ("hashCode".equals(name)) return System.identityHashCode(proxy);
                            if ("equals".equals(name)) return proxy == (mArgs != null && mArgs.length > 0 ? mArgs[0] : null);
                            return null;
                        }
                    }
            );
            cbBinder.attachInterface((IInterface) listenerProxy, LISTENER_DESCRIPTOR);

            if ("start".equals(action)) {
                Object reqParcel = buildEthernetRequest();
                Method m4 = findMethod(connector.getClass(), "startTethering", 4);
                if (m4 != null) {
                    m4.invoke(connector, reqParcel, callerPkg, null, listenerProxy);
                } else {
                    Method m3 = findMethod(connector.getClass(), "startTethering", 3);
                    if (m3 == null) throw new NoSuchMethodException("ITetheringConnector.startTethering");
                    m3.invoke(connector, reqParcel, callerPkg, listenerProxy);
                }
            } else {
                Method m4 = findMethod(connector.getClass(), "stopTethering", 4);
                if (m4 != null) {
                    m4.invoke(connector, TETHERING_ETHERNET, callerPkg, null, listenerProxy);
                } else {
                    Method m3 = findMethod(connector.getClass(), "stopTethering", 3);
                    if (m3 == null) throw new NoSuchMethodException("ITetheringConnector.stopTethering");
                    m3.invoke(connector, TETHERING_ETHERNET, callerPkg, listenerProxy);
                }
            }

            boolean completed = latch.await(8, TimeUnit.SECONDS);
            if (!completed) {
                System.err.println("ERROR: timeout waiting for TetheringService callback");
                System.exit(5);
                return;
            }

            int rc = resultCode.get();
            System.out.println("TETHER_" + action.toUpperCase() + "_RESULT=" + rc);
            System.exit(rc == 0 ? 0 : 10 + (rc & 0x7f));
        } catch (Throwable t) {
            System.err.println("ERROR: " + t.getClass().getName() + ": " + t.getMessage());
            t.printStackTrace(System.err);
            System.exit(1);
        }
    }
}
