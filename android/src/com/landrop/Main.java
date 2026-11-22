// LANdrop for Android: same wire protocol as the desktop app (main.go).
package com.landrop;

import android.app.Activity;
import android.content.ContentValues;
import android.content.Context;
import android.content.Intent;
import android.database.Cursor;
import android.net.Uri;
import android.net.wifi.WifiManager;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.provider.MediaStore;
import android.provider.OpenableColumns;
import android.view.inputmethod.EditorInfo;
import android.widget.ArrayAdapter;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ListView;
import android.widget.ScrollView;
import android.widget.TextView;

import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.io.RandomAccessFile;
import java.net.DatagramPacket;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.MulticastSocket;
import java.net.ServerSocket;
import java.net.Socket;
import java.net.SocketTimeoutException;
import java.nio.charset.StandardCharsets;
import java.text.SimpleDateFormat;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Date;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

public class Main extends Activity {
    static final String GROUP = "239.77.77.77";
    static final int MPORT = 7777;
    static final int PICK = 1;

    static class Peer { String id, name, addr; int port; long seen; }

    final Map<String, Peer> peers = new HashMap<>();
    final List<Peer> shown = new ArrayList<>();
    ArrayAdapter<String> adapter;
    TextView log;
    ScrollView logScroll;
    Peer selected;
    String id, name;
    volatile int port;
    ListView list;

    @Override
    protected void onCreate(Bundle b) {
        super.onCreate(b);
        name = getPreferences(MODE_PRIVATE).getString("name", Build.MODEL);
        id = Build.MODEL + "-" + System.nanoTime();

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setPadding(24, 24, 24, 24);
        root.setFitsSystemWindows(true);

        TextView title = new TextView(this);
        title.setText("Peers (tap to select)");
        list = new ListView(this);
        adapter = new ArrayAdapter<>(this, android.R.layout.simple_list_item_single_choice, new ArrayList<>());
        list.setAdapter(adapter);
        list.setChoiceMode(ListView.CHOICE_MODE_SINGLE);
        list.setOnItemClickListener((p, v, i, l) -> selected = shown.get(i));

        log = new TextView(this);
        log.setTextIsSelectable(true);
        logScroll = new ScrollView(this);
        logScroll.addView(log);

        EditText msg = new EditText(this);
        msg.setHint("Message · /name <new name>");
        msg.setSingleLine();
        msg.setImeOptions(EditorInfo.IME_ACTION_SEND);
        msg.setOnEditorActionListener((v, a, e) -> { submit(msg); return true; });
        Button send = new Button(this);
        send.setText("Send");
        send.setOnClickListener(v -> submit(msg));
        Button file = new Button(this);
        file.setText("File…");
        file.setOnClickListener(v -> {
            if (target() == null) return;
            Intent i = new Intent(Intent.ACTION_OPEN_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE).setType("*/*");
            i.putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true);
            startActivityForResult(i, PICK);
        });
        LinearLayout bar = new LinearLayout(this);
        bar.addView(msg, new LinearLayout.LayoutParams(0, -2, 1));
        bar.addView(send);
        bar.addView(file);

        root.addView(title);
        root.addView(list, new LinearLayout.LayoutParams(-1, 0, 1));
        root.addView(logScroll, new LinearLayout.LayoutParams(-1, 0, 1));
        root.addView(bar);
        setContentView(root);
        setTitle("LANdrop - " + name);

        WifiManager wifi = (WifiManager) getApplicationContext().getSystemService(Context.WIFI_SERVICE);
        WifiManager.MulticastLock lock = wifi.createMulticastLock("landrop");
        lock.acquire(); // ponytail: held for process lifetime; release in onDestroy if battery matters

        bg(this::listen);
        bg(this::discover);
        bg(this::announce);
        appendLog("received files go to Downloads/LANdrop");
    }

    void submit(EditText msg) {
        String s = msg.getText().toString();
        if (s.isEmpty()) return;
        if (s.startsWith("/name ")) {
            String n = s.substring(6).trim();
            if (n.isEmpty() || n.length() > 64) { appendLog("usage: /name <new name>"); return; }
            name = n;
            getPreferences(MODE_PRIVATE).edit().putString("name", n).apply();
            setTitle("LANdrop - " + n);
            appendLog("you are now \"" + n + "\"");
            msg.setText("");
            return;
        }
        Peer p = target();
        if (p == null) return;
        msg.setText("");
        appendLog("me -> " + p.name + ": " + s);
        bg(() -> {
            try (Socket c = dial(p)) {
                c.getOutputStream().write(header("chat", s, null, 0));
            } catch (Exception e) { appendLog("error: " + e.getMessage()); }
        });
    }

    Peer target() {
        if (selected == null) appendLog("select a peer first");
        return selected;
    }

    @Override
    protected void onActivityResult(int req, int res, Intent data) {
        if (req != PICK || res != RESULT_OK || data == null || selected == null) return;
        Peer p = selected;
        List<Uri> uris = new ArrayList<>();
        if (data.getClipData() != null)
            for (int i = 0; i < data.getClipData().getItemCount(); i++) uris.add(data.getClipData().getItemAt(i).getUri());
        else if (data.getData() != null) uris.add(data.getData());
        for (Uri u : uris) bg(() -> sendFile(p, u));
    }

    void sendFile(Peer p, Uri u) {
        String fname = "file";
        long size = 0;
        try (Cursor c = getContentResolver().query(u, null, null, null, null)) {
            if (c != null && c.moveToFirst()) {
                fname = c.getString(c.getColumnIndex(OpenableColumns.DISPLAY_NAME));
                size = c.getLong(c.getColumnIndex(OpenableColumns.SIZE));
            }
        }
        appendLog("sending " + fname + " (" + human(size) + ") -> " + p.name);
        long t = System.currentTimeMillis();
        try (Socket c = dial(p); InputStream in = getContentResolver().openInputStream(u)) {
            OutputStream out = c.getOutputStream();
            out.write(header("file", null, fname, size));
            long off = new JSONObject(readLine(c.getInputStream())).getLong("offset");
            for (long s = off; s > 0; ) s -= in.skip(s);
            copy(in, out, size - off);
            out.flush();
            c.shutdownOutput();
            appendLog("sent " + fname + " " + speed(size - off, t));
        } catch (Exception e) { appendLog("error: " + e.getMessage()); }
    }

    byte[] header(String type, String text, String fname, long size) throws Exception {
        JSONObject h = new JSONObject().put("type", type).put("from", name);
        if (text != null) h.put("text", text);
        if (fname != null) h.put("name", fname).put("size", size);
        return (h + "\n").getBytes(StandardCharsets.UTF_8);
    }

    Socket dial(Peer p) throws Exception {
        Socket c = new Socket();
        c.connect(new InetSocketAddress(p.addr, p.port), 5000);
        return c;
    }

    void listen() {
        try (ServerSocket ln = new ServerSocket(0)) {
            port = ln.getLocalPort();
            while (true) { Socket c = ln.accept(); bg(() -> handle(c)); }
        } catch (Exception e) { appendLog("listen error: " + e.getMessage()); }
    }

    void handle(Socket c) {
        try (Socket s = c) {
            InputStream in = s.getInputStream();
            JSONObject h = new JSONObject(readLine(in));
            String from = h.optString("from");
            if (h.optString("type").equals("chat")) { appendLog(from + ": " + h.optString("text")); return; }
            if (!h.optString("type").equals("file")) return;
            // trust boundary: keep only the last path segment, folders are flattened
            String fname = new File(h.optString("name")).getName();
            long size = h.optLong("size");
            if (fname.isEmpty() || fname.equals("..") || size < 0) return;
            File part = new File(getExternalFilesDir(null), fname + ".part");
            long off = part.length() <= size ? part.length() : 0; // resume keyed on name+size, like desktop
            try (RandomAccessFile f = new RandomAccessFile(part, "rw")) { f.setLength(off); }
            s.getOutputStream().write(("{\"offset\":" + off + "}\n").getBytes(StandardCharsets.UTF_8));
            appendLog("receiving " + fname + " (" + human(size) + ") from " + from);
            long t = System.currentTimeMillis();
            try (FileOutputStream out = new FileOutputStream(part, true)) {
                if (copy(in, out, size - off) != size - off) { appendLog("transfer interrupted, will resume: " + fname); return; }
            }
            publish(part, fname);
            part.delete();
            appendLog("saved Downloads/LANdrop/" + fname + " " + speed(size - off, t));
        } catch (Exception e) { appendLog("error: " + e.getMessage()); }
    }

    // publish copies the finished file into the public Downloads folder (MediaStore renames duplicates).
    void publish(File src, String fname) throws Exception {
        ContentValues v = new ContentValues();
        v.put(MediaStore.Downloads.DISPLAY_NAME, fname);
        v.put(MediaStore.Downloads.RELATIVE_PATH, Environment.DIRECTORY_DOWNLOADS + "/LANdrop");
        Uri u = getContentResolver().insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, v);
        try (InputStream in = new java.io.FileInputStream(src); OutputStream out = getContentResolver().openOutputStream(u)) {
            copy(in, out, src.length());
        }
    }

    void announce() {
        String last = null;
        while (true) {
            // fresh socket each round so a Wi-Fi reconnect picks up the new interface
            try (MulticastSocket s = new MulticastSocket()) {
                java.net.NetworkInterface ni = wifiIf();
                if (ni != null) s.setNetworkInterface(ni);
                if (port != 0) {
                    byte[] b = new JSONObject().put("id", id).put("name", name).put("port", port).toString().getBytes(StandardCharsets.UTF_8);
                    s.send(new DatagramPacket(b, b.length, InetAddress.getByName(GROUP), MPORT));
                }
                last = null;
            } catch (Exception e) {
                String m = "multicast error: " + e.getMessage();
                if (!m.equals(last)) appendLog(m); // log once, not every 2s
                last = m;
            }
            try { Thread.sleep(2000); } catch (InterruptedException e) { return; }
        }
    }

    // The Wi-Fi interface: default multicast route may be mobile data/VPN, which gives EPERM.
    static java.net.NetworkInterface wifiIf() throws java.net.SocketException {
        java.net.NetworkInterface pick = null;
        for (java.net.NetworkInterface n : java.util.Collections.list(java.net.NetworkInterface.getNetworkInterfaces())) {
            if (!n.isUp() || n.isLoopback() || !n.supportsMulticast()) continue;
            boolean v4 = false;
            for (InetAddress a : java.util.Collections.list(n.getInetAddresses())) v4 |= a instanceof java.net.Inet4Address;
            if (!v4) continue;
            if (n.getName().startsWith("wlan")) return n;
            if (pick == null && !n.getName().startsWith("rmnet") && !n.getName().startsWith("tun")) pick = n;
        }
        return pick;
    }

    void discover() {
        try (MulticastSocket s = new MulticastSocket(MPORT)) {
            java.net.NetworkInterface ni = wifiIf();
            s.joinGroup(new java.net.InetSocketAddress(InetAddress.getByName(GROUP), MPORT), ni);
            s.setSoTimeout(3000);
            byte[] buf = new byte[1500];
            while (true) {
                DatagramPacket pk = new DatagramPacket(buf, buf.length);
                try {
                    s.receive(pk);
                    JSONObject j = new JSONObject(new String(pk.getData(), 0, pk.getLength(), StandardCharsets.UTF_8));
                    Peer p = new Peer();
                    p.id = j.getString("id"); p.name = j.getString("name"); p.port = j.getInt("port");
                    p.addr = pk.getAddress().getHostAddress(); p.seen = System.currentTimeMillis();
                    if (!p.id.equals(id)) synchronized (peers) { peers.put(p.id, p); }
                } catch (SocketTimeoutException ignored) {
                } catch (Exception ignored) { continue; } // bad beacon
                refreshPeers();
            }
        } catch (Exception e) { appendLog("multicast error: " + e.getMessage()); }
    }

    void refreshPeers() {
        List<Peer> ps;
        synchronized (peers) {
            peers.values().removeIf(p -> System.currentTimeMillis() - p.seen > 7000);
            ps = new ArrayList<>(peers.values());
        }
        Collections.sort(ps, (a, b) -> a.name.compareTo(b.name));
        runOnUiThread(() -> {
            String sel = selected == null ? null : selected.id;
            selected = null;
            shown.clear(); shown.addAll(ps);
            adapter.clear();
            list.clearChoices();
            for (int i = 0; i < ps.size(); i++) {
                adapter.add(ps.get(i).name + " (" + ps.get(i).addr + ")");
                if (ps.get(i).id.equals(sel)) { selected = ps.get(i); list.setItemChecked(i, true); }
            }
        });
    }

    // readLine reads one '\n'-terminated line byte by byte so the stream keeps the body that follows.
    static String readLine(InputStream in) throws Exception {
        ByteArrayOutputStream b = new ByteArrayOutputStream();
        for (int c; (c = in.read()) != '\n'; ) {
            if (c < 0) throw new Exception("connection closed");
            b.write(c);
        }
        return b.toString("UTF-8");
    }

    static long copy(InputStream in, OutputStream out, long n) throws Exception {
        byte[] buf = new byte[1 << 16];
        long done = 0;
        while (done < n) {
            int r = in.read(buf, 0, (int) Math.min(buf.length, n - done));
            if (r < 0) break;
            out.write(buf, 0, r);
            done += r;
        }
        return done;
    }

    static String human(double b) {
        for (String u : new String[]{"B", "KB", "MB", "GB", "TB"}) {
            if (b < 1000) return String.format("%.1f %s", b, u);
            b /= 1000;
        }
        return String.format("%.1f PB", b);
    }

    static String speed(long bytes, long startMs) {
        double s = Math.max(System.currentTimeMillis() - startMs, 1) / 1000.0;
        return String.format("in %.1fs (%s/s)", s, human(bytes / s));
    }

    void appendLog(String s) {
        String line = new SimpleDateFormat("HH:mm:ss ").format(new Date()) + s + "\n";
        runOnUiThread(() -> { log.append(line); logScroll.post(() -> logScroll.fullScroll(ScrollView.FOCUS_DOWN)); });
    }

    static void bg(Runnable r) { new Thread(r).start(); }
}
