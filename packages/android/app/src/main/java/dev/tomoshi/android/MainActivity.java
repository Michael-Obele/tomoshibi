package dev.tomoshi.android;

import android.Manifest;
import android.app.Activity;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.text.Editable;
import android.text.InputType;
import android.text.TextWatcher;
import android.webkit.WebView;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.Switch;
import android.widget.TextView;

import org.json.JSONObject;

// -javapkg dev.tomoshi + gobind appending the Go package name (mobile).
import dev.tomoshi.mobile.Mobile;

// Plain framework-view shell: fields feed TomoshiService, the WebView is a
// local dashboard peek, and status polls the Go wrapper every 2 seconds.
public class MainActivity extends Activity {
    private static final String PREFS = "tomoshi";
    private static final String KEY_PORT = "port";
    private static final String KEY_API_KEY = "api_key";
    private static final String KEY_BIND_LAN = "bind_lan";
    private static final long POLL_MS = 2000;

    private final Handler handler = new Handler(Looper.getMainLooper());
    private TextView statusText;
    private EditText portField;
    private EditText apiKeyField;
    private Switch lanSwitch;
    private WebView webView;
    private boolean webViewLoaded;

    private final Runnable poll = new Runnable() {
        @Override
        public void run() {
            refreshStatus();
            handler.postDelayed(this, POLL_MS);
        }
    };

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        requestNotificationPermission();

        SharedPreferences prefs = getSharedPreferences(PREFS, MODE_PRIVATE);
        // TODO[security]: Keystore-wrap the API key; it currently sits in
        // plain MODE_PRIVATE prefs (app-private, but not encrypted).
        String savedKey = prefs.getString(KEY_API_KEY, "");

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        int pad = (int) (16 * getResources().getDisplayMetrics().density);
        root.setPadding(pad, pad, pad, pad);

        statusText = new TextView(this);
        statusText.setText("Stopped");

        portField = new EditText(this);
        portField.setHint("Port");
        portField.setInputType(InputType.TYPE_CLASS_NUMBER);
        portField.setText(prefs.getString(KEY_PORT, "7431"));

        apiKeyField = new EditText(this);
        apiKeyField.setHint("API key (password)");
        apiKeyField.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
        apiKeyField.setText(savedKey);

        lanSwitch = new Switch(this);
        lanSwitch.setText("Bind LAN (0.0.0.0)");
        lanSwitch.setChecked(prefs.getBoolean(KEY_BIND_LAN, false) && !savedKey.isEmpty());
        lanSwitch.setEnabled(!savedKey.isEmpty());

        TextView lanHint = new TextView(this);
        lanHint.setText("LAN bind stays off until an API key is set: the server refuses 0.0.0.0 without one.");

        Button startButton = new Button(this);
        startButton.setText("Start");
        startButton.setOnClickListener(v -> startServer());

        Button stopButton = new Button(this);
        stopButton.setText("Stop");
        stopButton.setOnClickListener(v -> stopService(new Intent(this, TomoshiService.class)));

        Button dashboardButton = new Button(this);
        dashboardButton.setText("Dashboard");
        dashboardButton.setOnClickListener(v -> {
            String url = "http://127.0.0.1:" + port() + "/v1/control";
            startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(url)));
        });

        LinearLayout buttons = new LinearLayout(this);
        buttons.setOrientation(LinearLayout.HORIZONTAL);
        buttons.addView(startButton, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));
        buttons.addView(stopButton, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));
        buttons.addView(dashboardButton, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));

        webView = new WebView(this);
        webView.setLayoutParams(new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, 0, 1));

        root.addView(statusText);
        root.addView(portField);
        root.addView(apiKeyField);
        root.addView(lanSwitch);
        root.addView(lanHint);
        root.addView(buttons);
        root.addView(webView);

        // Dynamic height, no ScrollView: a ScrollView measures children with
        // UNSPECIFIED height, collapsing a weighted WebView to zero (the
        // blank-area bug in the first device run). Weight 1 instead fills
        // whatever screen space remains and rebalances on rotation/keyboard;
        // the WebView scrolls its own page internally. Content-measured
        // heights (JS scrollHeight bridges) are a documented nest of races
        // and doubling bugs, so they are deliberately not used here.
        setContentView(root);

        apiKeyField.addTextChangedListener(new TextWatcher() {
            @Override
            public void beforeTextChanged(CharSequence s, int start, int count, int after) {
            }

            @Override
            public void onTextChanged(CharSequence s, int start, int before, int count) {
                boolean hasKey = s.length() > 0;
                lanSwitch.setEnabled(hasKey);
                if (!hasKey && lanSwitch.isChecked()) {
                    lanSwitch.setChecked(false);
                }
            }

            @Override
            public void afterTextChanged(Editable s) {
            }
        });
    }

    @Override
    protected void onResume() {
        super.onResume();
        handler.post(poll);
    }

    @Override
    protected void onPause() {
        handler.removeCallbacks(poll);
        savePrefs();
        super.onPause();
    }

    private void startServer() {
        savePrefs();
        Intent intent = new Intent(this, TomoshiService.class);
        intent.putExtra(TomoshiService.EXTRA_PORT, portField.getText().toString().trim());
        intent.putExtra(TomoshiService.EXTRA_API_KEY, apiKeyField.getText().toString());
        intent.putExtra(TomoshiService.EXTRA_BIND_LAN, lanSwitch.isChecked());
        // startForegroundService exists from API 26; API 24-25 use startService.
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            startForegroundService(intent);
        } else {
            startService(intent);
        }
        // No optimistic WebView load here: refreshStatus loads it once the
        // poll first observes running:true (the server may refuse to start).
    }

    // API 33+ hides notifications without this runtime grant; denial only
    // hides the foreground notification, it never blocks the server.
    private void requestNotificationPermission() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS)
                        != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 0);
        }
    }

    private String port() {
        String text = portField.getText().toString().trim();
        return text.isEmpty() ? "7431" : text;
    }

    private void savePrefs() {
        // TODO[security]: Keystore-wrap the API key (see onCreate note).
        getSharedPreferences(PREFS, MODE_PRIVATE).edit()
                .putString(KEY_PORT, portField.getText().toString().trim())
                .putString(KEY_API_KEY, apiKeyField.getText().toString())
                .putBoolean(KEY_BIND_LAN, lanSwitch.isChecked())
                .apply();
    }

    private void refreshStatus() {
        String raw = Mobile.status();
        String text;
        boolean running = false;
        try {
            JSONObject st = new JSONObject(raw);
            running = st.optBoolean("running");
            if (running) {
                text = "Running at " + st.optString("addr");
            } else {
                text = "Stopped";
            }
            // A refused start lands here via the wrapper's error field.
            String err = st.optString("error");
            if (!err.isEmpty()) {
                text += "\n" + err;
            }
        } catch (Exception e) {
            text = raw;
        }
        statusText.setText(text);
        if (running && !webViewLoaded) {
            webView.loadUrl("http://127.0.0.1:" + port() + "/");
            webViewLoaded = true;
        } else if (!running) {
            webViewLoaded = false;
        }
    }
}
