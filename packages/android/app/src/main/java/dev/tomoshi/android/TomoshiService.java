package dev.tomoshi.android;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.os.Build;
import android.os.IBinder;

import org.json.JSONObject;

import java.util.concurrent.atomic.AtomicInteger;

import dev.tomoshi.mobile.Mobile;

// Owns the Go server lifecycle. The foreground notification goes up FIRST
// (the system demands it promptly after startForegroundService), then
// Mobile.start runs on a background thread so the main thread never blocks;
// a refused start updates the notification with the error and stops us.
public class TomoshiService extends Service {
    static final String EXTRA_PORT = "port";
    static final String EXTRA_API_KEY = "api_key";
    static final String EXTRA_BIND_LAN = "bind_lan";
    private static final String ACTION_STOP = "dev.tomoshi.android.STOP";
    private static final String CHANNEL = "tomoshi";
    private static final int NOTIFICATION_ID = 1;

    // Latest start attempt wins; a superseded background start touches nothing.
    private final AtomicInteger generation = new AtomicInteger();

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        if (intent != null && ACTION_STOP.equals(intent.getAction())) {
            stopSelf();
            return START_NOT_STICKY;
        }

        startForegroundWithNotification("Tomoshi running", "Starting…");

        int gen = generation.incrementAndGet();
        String port = intent == null ? "" : intent.getStringExtra(EXTRA_PORT);
        if (port == null) {
            port = "";
        }
        String apiKey = intent == null ? "" : intent.getStringExtra(EXTRA_API_KEY);
        if (apiKey == null) {
            apiKey = "";
        }
        boolean bindLAN = intent != null && intent.getBooleanExtra(EXTRA_BIND_LAN, false);
        String configJson = buildConfigJson(port, apiKey, bindLAN);

        new Thread(() -> startOnBackground(gen, configJson)).start();
        return START_STICKY;
    }

    private String buildConfigJson(String port, String apiKey, boolean bindLAN) {
        JSONObject cfg = new JSONObject();
        try {
            cfg.put("port", port);
            cfg.put("dataDir", getFilesDir().getAbsolutePath());
            cfg.put("apiKey", apiKey);
            cfg.put("bindLAN", bindLAN);
            cfg.put("allowEval", false);
        } catch (Exception ignored) {
            // JSONObject only throws on a null key, which cannot happen here.
        }
        return cfg.toString();
    }

    private void startOnBackground(int gen, String configJson) {
        String raw = Mobile.start(configJson);
        if (generation.get() != gen) {
            return;
        }
        String error = refusalError(raw);
        if (error != null) {
            updateNotification("Tomoshi failed to start", error);
            stopSelf();
            return;
        }
        String addr = "";
        try {
            addr = new JSONObject(raw).optString("addr");
        } catch (Exception ignored) {
            // Status stays informative via the activity poll either way.
        }
        updateNotification("Tomoshi running", addr.isEmpty() ? "Running" : "Running at " + addr);
    }

    // Returns the refusal reason when the wrapper reports not-running (or an
    // error), else null. Unparseable output counts as a refusal, shown raw.
    private String refusalError(String raw) {
        try {
            JSONObject st = new JSONObject(raw);
            String err = st.optString("error");
            if (!st.optBoolean("running") || !err.isEmpty()) {
                return err.isEmpty() ? "Server did not start: " + raw : err;
            }
            return null;
        } catch (Exception e) {
            return "Server did not start: " + raw;
        }
    }

    private Notification buildNotification(String title, String text) {
        Intent stopIntent = new Intent(this, TomoshiService.class).setAction(ACTION_STOP);
        PendingIntent stopPending = PendingIntent.getService(this, 0, stopIntent,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
        Notification.Builder builder = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
                ? new Notification.Builder(this, CHANNEL)
                : new Notification.Builder(this);
        return builder
                .setContentTitle(title)
                .setContentText(text)
                .setSmallIcon(android.R.drawable.ic_dialog_info)
                .addAction(new Notification.Action.Builder(null, "Stop", stopPending).build())
                .build();
    }

    private void ensureChannel() {
        NotificationManager nm = getSystemService(NotificationManager.class);
        if (nm != null && nm.getNotificationChannel(CHANNEL) == null) {
            nm.createNotificationChannel(new NotificationChannel(
                    CHANNEL, "Tomoshi", NotificationManager.IMPORTANCE_LOW));
        }
    }

    private void startForegroundWithNotification(String title, String text) {
        ensureChannel();
        Notification notification = buildNotification(title, text);
        // specialUse typing exists from API 34; older releases take the plain call.
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(NOTIFICATION_ID, notification,
                    ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        } else {
            startForeground(NOTIFICATION_ID, notification);
        }
    }

    private void updateNotification(String title, String text) {
        ensureChannel();
        NotificationManager nm = getSystemService(NotificationManager.class);
        if (nm != null) {
            nm.notify(NOTIFICATION_ID, buildNotification(title, text));
        }
    }

    @Override
    public void onDestroy() {
        // Stop drains under a bounded context, but even that must not block
        // the main thread during service teardown.
        new Thread(() -> Mobile.stop()).start();
        super.onDestroy();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }
}
