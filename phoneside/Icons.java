import android.app.Application;
import android.content.Context;
import android.content.Intent;
import android.content.pm.ApplicationInfo;
import android.content.pm.PackageManager;
import android.content.pm.ResolveInfo;
import android.graphics.Bitmap;
import android.graphics.Canvas;
import android.graphics.drawable.Drawable;
import android.os.Looper;
import java.io.BufferedOutputStream;
import java.io.ByteArrayOutputStream;
import java.io.DataOutputStream;
import java.io.FileDescriptor;
import java.io.FileOutputStream;
import java.lang.reflect.Constructor;
import java.lang.reflect.Field;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/**
 * Runs on the phone through app_process and writes every app's name and icon to standard output.
 * It only reads, needs no installation and has no network access of its own.
 * Each app: package, name (both length + UTF-8), 1 if it is in the app drawer, PNG (length + bytes).
 */
public final class Icons {
    private static final int SIZE = 96;

    public static void main(String[] args) throws Exception {
        DataOutputStream out = new DataOutputStream(new BufferedOutputStream(new FileOutputStream(FileDescriptor.out), 1 << 16));
        System.setOut(System.err); // nothing else may write into the data
        out.writeBytes("PTICONS1");
        Looper.prepareMainLooper();
        PackageManager pm = context().getPackageManager();

        Map<String, ResolveInfo> drawer = new HashMap<String, ResolveInfo>();
        Intent main = new Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_LAUNCHER);
        for (ResolveInfo r : pm.queryIntentActivities(main, 0x200)) if (!drawer.containsKey(r.activityInfo.packageName)) drawer.put(r.activityInfo.packageName, r);

        List<ApplicationInfo> all = new ArrayList<ApplicationInfo>();
        List<ApplicationInfo> rest = new ArrayList<ApplicationInfo>();
        for (ApplicationInfo a : pm.getInstalledApplications(0x200 | 0x2000)) { // turned off and removed ones too
            (drawer.containsKey(a.packageName) ? all : rest).add(a);
        }
        all.addAll(rest); // the ones people recognise come first
        for (ApplicationInfo a : all) {
            String label = a.packageName;
            byte[] png = new byte[0];
            try {
                label = String.valueOf(pm.getApplicationLabel(a));
            } catch (Throwable t) {
                System.err.println(a.packageName + " name: " + t);
            }
            try {
                // Some apps set an icon only on their drawer entry.
                if (a.icon != 0) png = draw(a.loadIcon(pm));
                else if (drawer.containsKey(a.packageName)) png = draw(drawer.get(a.packageName).loadIcon(pm));
            } catch (Throwable t) {
                System.err.println(a.packageName + " icon: " + t);
            }
            text(out, a.packageName);
            text(out, label);
            out.writeByte(drawer.containsKey(a.packageName) ? 1 : 0);
            out.writeInt(png.length);
            out.write(png);
            out.flush();
        }
        out.writeInt(-1);
        out.flush();
        System.exit(0);
    }

    private static void text(DataOutputStream out, String s) throws Exception {
        byte[] b = s.getBytes("UTF-8");
        out.writeInt(b.length);
        out.write(b);
    }

    private static byte[] draw(Drawable d) {
        Bitmap b = Bitmap.createBitmap(SIZE, SIZE, Bitmap.Config.ARGB_8888);
        d.setBounds(0, 0, SIZE, SIZE);
        d.draw(new Canvas(b));
        ByteArrayOutputStream o = new ByteArrayOutputStream();
        b.compress(Bitmap.CompressFormat.PNG, 100, o);
        b.recycle();
        return o.toByteArray();
    }

    /** A system context without a real app around it. Some makers break the first way, so there is a second. */
    private static Context context() throws Exception {
        Class<?> at = Class.forName("android.app.ActivityThread");
        Object thread;
        try {
            thread = at.getDeclaredMethod("systemMain").invoke(null);
        } catch (Throwable t) {
            System.err.println("systemMain: " + t.getCause());
            Constructor<?> c = at.getDeclaredConstructor();
            c.setAccessible(true);
            thread = c.newInstance();
            set(at, "sCurrentActivityThread", null, thread);
            set(at, "mSystemThread", thread, Boolean.TRUE);
        }
        Context ctx = (Context) at.getDeclaredMethod("getSystemContext").invoke(thread);
        Field app = at.getDeclaredField("mInitialApplication"); // drawing round or square icons asks for it
        app.setAccessible(true);
        if (app.get(thread) == null) {
            Application a = new Application();
            java.lang.reflect.Method attach = android.content.ContextWrapper.class.getDeclaredMethod("attachBaseContext", Context.class);
            attach.setAccessible(true);
            attach.invoke(a, ctx);
            app.set(thread, a);
        }
        return ctx;
    }

    private static void set(Class<?> c, String name, Object on, Object value) throws Exception {
        Field f = c.getDeclaredField(name);
        f.setAccessible(true);
        f.set(on, value);
    }
}
