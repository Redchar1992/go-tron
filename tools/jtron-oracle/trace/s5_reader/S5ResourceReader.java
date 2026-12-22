import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.JarURLConnection;
import java.net.URL;
import java.net.URLClassLoader;
import java.net.URLConnection;
import java.nio.charset.StandardCharsets;
import java.nio.file.DirectoryStream;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.security.CodeSource;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.Arrays;
import java.util.Enumeration;
import java.util.HashSet;
import java.util.Set;
import java.util.TreeMap;
import java.util.jar.JarEntry;
import java.util.zip.ZipEntry;
import java.util.zip.ZipFile;

/** G07 v2 resource reader, not a runner or an isolation attestation. Java 8 API. */
public final class S5ResourceReader {
    static final String FIXTURE_SCHEMA = "g12-fixture-resource-observation-v1";
    static final String LIVE_SCHEMA = "s5-v37-resource-observation-v2";
    private static final String REQUEST = "G07-RESOURCE-READ-V2";
    private static final int MAX_REQUEST = 96 << 10;
    private static final int MAX_GUARD = 64 << 10;
    private static final int MAX_ARCHIVE = 256 << 20;
    private static final int MAX_FIXTURE = 32 << 10;
    private static final int MAX_OUTPUT = 1 << 20; // existing v2 JSON receipt limit
    private static final int MAX_ENUMERATION = 64; // existing v2 count limit
    private static final int MAX_MEMBER = 1 << 20;
    private static final int MAX_FIXTURE_MEMBER = 1 << 10;
    private static final long MAX_QUERIED_BYTES = 64L << 20;

    private S5ResourceReader() {}

    static final class Refusal extends IOException {
        Refusal(String message) { super(message); }
    }

    private static void need(boolean ok, String problem) throws Refusal {
        if (!ok) throw new Refusal(problem);
    }

    private static String pin(String value, String field) throws Refusal {
        need(value.matches("[0-9a-f]{64}"), "invalid " + field);
        return value;
    }

    private static int decimal(String text, int limit, String field) throws Refusal {
        need(text.matches("[1-9][0-9]{0,8}"), "invalid " + field);
        int n = Integer.parseInt(text);
        need(n <= limit, field + " exceeds limit");
        return n;
    }

    private static boolean safePath(String path) {
        if (path.length() > 512 || !path.matches("[A-Za-z0-9_.$/+-]+")) return false;
        for (String part : path.split("/", -1)) {
            if (part.isEmpty() || ".".equals(part) || "..".equals(part)) return false;
        }
        return true;
    }

    private static Path absolute(String value, String field) throws Refusal {
        need(value.startsWith("/") && safePath(value.substring(1)), "invalid " + field);
        return Paths.get(value);
    }

    private static boolean fixtureName(String path) {
        return path.matches("g12/fixture/[A-Za-z0-9_.$+-]+\\.(txt|class)");
    }

    private static MessageDigest sha256() {
        try {
            return MessageDigest.getInstance("SHA-256");
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException("SHA-256 unavailable", e);
        }
    }

    private static String hex(byte[] raw) {
        StringBuilder out = new StringBuilder(2 * raw.length);
        for (byte b : raw) {
            out.append(Character.forDigit((b & 255) >>> 4, 16));
            out.append(Character.forDigit(b & 15, 16));
        }
        return out.toString();
    }

    private static String sha(byte[] bytes) { return hex(sha256().digest(bytes)); }

    private static byte[] bounded(InputStream stream, int limit) throws IOException {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        byte[] block = new byte[8192];
        int n;
        while ((n = stream.read(block, 0, Math.min(block.length, limit - out.size() + 1))) != -1) {
            need(n > 0 && n <= limit - out.size(), "input byte limit exceeded");
            out.write(block, 0, n);
        }
        return out.toByteArray();
    }

    private static boolean role(String value) {
        return "control".equals(value) || "instrumented".equals(value);
    }

    private static String field(String[] lines, int index, String key) throws Refusal {
        need(index < lines.length && lines[index].startsWith(key + "="), "expected field " + key);
        return lines[index].substring(key.length() + 1);
    }

    static final class Request {
        final boolean fixture;
        final String role, plan, inventory, review, archive, jdk, policy, classesPin, source;
        final Path cwd, classes, jar;
        final int archiveBytes;
        final String[] names;

        Request(String[] args, InputStream stdin) throws IOException {
            need(args.length >= 3 && role(args[1])
                    && ("fixture".equals(args[0]) || "reviewed".equals(args[0])),
                    "usage: S5ResourceReader fixture|reviewed ROLE REQUEST_SHA256 [GUARD_SHA256]");
            fixture = "fixture".equals(args[0]);
            need(args.length == (fixture ? 3 : 4), "missing independent before-lookup guard pin or unexpected argument");
            role = args[1];
            String expected = pin(args[2], "request SHA-256");
            String guardPin = fixture ? "-" : pin(args[3], "independent before-lookup guard pin");
            byte[] packet = bounded(stdin, MAX_REQUEST + MAX_GUARD + 1);
            int end = 0;
            while (end + 1 < packet.length && !(packet[end] == '\n' && packet[end + 1] == '\n')) {
                byte b = packet[end++];
                need(b == '\n' || (b >= 32 && b <= 126), "non-ASCII or control in request");
            }
            need(end + 1 < packet.length && end + 1 <= MAX_REQUEST, "missing or oversized request frame");
            byte[] request = Arrays.copyOfRange(packet, 0, end + 1);
            need(sha(request).equals(expected), "request SHA-256 mismatch");
            byte[] guard = Arrays.copyOfRange(packet, end + 2, packet.length);
            if (fixture) {
                need(guard.length == 0, "fixtures cannot carry a guard receipt");
            } else {
                // The independent runner must validate the contents and denials.
                // Matching opaque bytes here binds its handoff, not its authority.
                need(guard.length > 0 && guard.length <= MAX_GUARD && sha(guard).equals(guardPin),
                        "missing or mismatched independently pinned guard bytes");
                need("Linux".equals(System.getProperty("os.name"))
                                && "amd64".equals(System.getProperty("os.arch"))
                                && "1.8.0_514-b01".equals(System.getProperty("java.runtime.version")),
                        "reviewed lane requires the pinned Linux x86_64 Java 8 release");
            }
            String[] lines = new String(request, StandardCharsets.US_ASCII).split("\n", -1);
            need(lines.length >= 17 && REQUEST.equals(lines[0]), "bad request header");
            need(args[0].equals(field(lines, 1, "mode")) && role.equals(field(lines, 2, "role")),
                    "request mode or role mismatch");
            plan = pin(field(lines, 3, "planSHA256"), "plan SHA-256");
            inventory = pin(field(lines, 4, "inventorySHA256"), "inventory SHA-256");
            review = lanePin(field(lines, 5, "entryReviewSHA256"), "entry review SHA-256");
            archive = pin(field(lines, 6, "archiveSHA256"), "archive SHA-256");
            archiveBytes = decimal(field(lines, 7, "archiveBytes"), fixture ? MAX_FIXTURE : MAX_ARCHIVE, "archive bytes");
            jdk = lanePin(field(lines, 8, "jdkTreeSHA256"), "JDK tree SHA-256");
            policy = lanePin(field(lines, 9, "policySHA256"), "policy SHA-256");
            classesPin = pin(field(lines, 10, "probeClassesSHA256"), "probe classes SHA-256");
            need(guardPin.equals(field(lines, 11, "beforeLookupSHA256")), "guard pin differs from the request");
            cwd = absolute(field(lines, 12, "workingDirectory"), "working directory");
            classes = absolute(field(lines, 13, "launchClasspath"), "launch classpath");
            source = field(lines, 14, "lookupFileURL");
            need(source.startsWith("file:"), "lookup must use a single canonical file URL");
            jar = absolute(source.substring(5), "archive path");
            need(source.equals("file:" + jar) && jar.getFileName().toString().endsWith(".jar"),
                    "lookup must use a single canonical JAR URL");
            need(role.equals(cwd.getFileName().toString())
                            && classes.equals(cwd.getParent().resolve("probe/classes")),
                    "working directory/launch classpath not in the bound role layout");
            if (fixture) need(jar.equals(cwd.resolve("fixture.jar")), "lookup not the role's fixture.jar");
            int count = decimal(field(lines, 15, "queryCount"), fixture ? 16 : 267, "query count");
            need((fixture || count == 267) && lines.length == count + 17 && lines[lines.length - 1].isEmpty(),
                    "incomplete or extra query frame");
            names = Arrays.copyOfRange(lines, 16, 16 + count);
            Set<String> seen = new HashSet<>();
            for (int i = 0; i < names.length; i++) {
                String name = names[i];
                need(safePath(name) && (!fixture || fixtureName(name)) && seen.add(name),
                        "invalid or repeated query at slot " + (i + 1));
            }
        }

        private String lanePin(String value, String key) throws Refusal {
            if (!fixture) return pin(value, key);
            need("-".equals(value), "fixture cannot claim " + key);
            return null;
        }
    }

    private static void plain(Path path, String kind) throws IOException {
        need(Files.isRegularFile(path, LinkOption.NOFOLLOW_LINKS) && path.equals(path.toRealPath()),
                "not a canonical regular " + kind);
    }

    private static void verifyLaunch(Request request) throws Exception {
        need(request.cwd.toString().equals(System.getProperty("user.dir"))
                        && Files.isDirectory(request.cwd, LinkOption.NOFOLLOW_LINKS)
                        && request.cwd.equals(request.cwd.toRealPath()) && Files.isSameFile(Paths.get("."), request.cwd),
                "working directory does not match the role");
        CodeSource code = S5ResourceReader.class.getProtectionDomain().getCodeSource();
        need(request.classes.toString().equals(System.getProperty("java.class.path"))
                        && Files.isDirectory(request.classes, LinkOption.NOFOLLOW_LINKS)
                        && request.classes.equals(request.classes.toRealPath())
                        && code != null && request.classes.equals(Paths.get(code.getLocation().toURI()))
                        && S5ResourceReader.class.getClassLoader() == ClassLoader.getSystemClassLoader()
                        && System.getProperty("java.system.class.loader") == null,
                "launch classpath or reader code source does not match");
        for (String key : new String[]{"CLASSPATH", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS"}) {
            need(System.getenv(key) == null, "ambient launcher override: " + key);
        }
        TreeMap<String, String> hashes = new TreeMap<>();
        try (DirectoryStream<Path> files = Files.newDirectoryStream(request.classes)) {
            for (Path path : files) {
                String name = path.getFileName().toString();
                need(hashes.size() < 16 && name.matches("S5ResourceReader(\\$[A-Za-z0-9_$]+)?\\.class"),
                        "extra entry in the reader classpath");
                plain(path, "reader class");
                try (InputStream in = Files.newInputStream(path, LinkOption.NOFOLLOW_LINKS)) {
                    byte[] raw = bounded(in, 64 << 10);
                    need(raw.length >= 8 && hex(Arrays.copyOf(raw, 8)).equals("cafebabe00000034"),
                            "reader class is not Java 8 bytecode");
                    hashes.put(name, sha(raw));
                }
            }
        }
        need(hashes.containsKey("S5ResourceReader.class"), "missing reader class");
        StringBuilder manifest = new StringBuilder();
        hashes.forEach((name, digest) -> manifest.append(digest).append("  ").append(name).append('\n'));
        need(sha(manifest.toString().getBytes(StandardCharsets.US_ASCII)).equals(request.classesPin),
                "probe classes SHA-256 mismatch");
    }

    private static void verifyArchive(Request request, String stage) throws IOException {
        plain(request.jar, "bound archive");
        need(Files.size(request.jar) == request.archiveBytes, stage + ": archive size mismatch");
        MessageDigest digest = sha256();
        long bytes = 0;
        byte[] buf = new byte[64 << 10];
        try (InputStream stream = Files.newInputStream(request.jar, LinkOption.NOFOLLOW_LINKS)) {
            int n;
            while ((n = stream.read(buf, 0, (int)Math.min(buf.length, request.archiveBytes - bytes + 1))) != -1) {
                bytes += n;
                need(n > 0 && bytes <= request.archiveBytes, stage + ": archive exceeds pinned size");
                digest.update(buf, 0, n);
            }
        }
        need(bytes == request.archiveBytes && hex(digest.digest()).equals(request.archive),
                stage + ": archive SHA-256 or size mismatch");
    }

    private static void checkFixture(Path jar) throws IOException {
        // Not part of reviewed lookup. Never use ZIP iteration to generate observations.
        try (ZipFile zip = new ZipFile(jar.toFile())) {
            need(zip.size() > 0 && zip.size() <= 32, "invalid fixture member count");
            Enumeration<? extends ZipEntry> members = zip.entries();
            while (members.hasMoreElements()) {
                ZipEntry m = members.nextElement();
                need(fixtureName(m.getName()) && m.getMethod() == ZipEntry.STORED && m.getSize() >= 0
                                && m.getSize() <= 4096, "out-of-scope fixture member");
                try (InputStream in = zip.getInputStream(m)) {
                    byte[] bytes = bounded(in, 4096);
                    need(bytes.length == m.getSize(), "truncated fixture member");
                    for (byte b : bytes) {
                        need((b >= 32 && b <= 126) || b == '\t' || b == '\r' || b == '\n',
                                "fixture contains non-text payload");
                    }
                }
            }
        }
    }

    static final class Budget {
        long left;
        Budget(long bytes) { left = bytes; }
    }

    private static final class Observation {
        final String url, source, entry, digest;
        final int bytes;
        Observation(String url, String source, String entry, String digest, int bytes) {
            this.url = url; this.source = source; this.entry = entry; this.digest = digest; this.bytes = bytes;
        }
        String json() {
            return "{\"url\":" + quoted(url) + ",\"jarFileURL\":" + quoted(source)
                    + ",\"entry\":" + quoted(entry) + ",\"sha256\":" + quoted(digest) + ",\"bytes\":" + bytes + "}";
        }
        boolean sameContent(Observation other) { return bytes == other.bytes && digest.equals(other.digest); }
    }

    private static boolean sameEncodedMember(String raw, String path) {
        if (raw.length() > path.length() * 3 || !raw.matches("[A-Za-z0-9_.$/+%\\-]+")) return false;
        int next = 0;
        for (int i = 0; i < raw.length(); i++) {
            int c = raw.charAt(i);
            if (c == '%') {
                if (i + 2 >= raw.length()) return false;
                int hi = Character.digit(raw.charAt(++i), 16), lo = Character.digit(raw.charAt(++i), 16);
                if (hi < 0 || lo < 0) return false;
                c = (hi << 4) | lo;
            }
            if (next == path.length() || c != path.charAt(next++)) return false;
        }
        return next == path.length();
    }

    private static Observation readMember(URL found, String source, String path, int limit, Budget budget)
            throws IOException {
        need(found != null, "missing resource");
        String raw = found.toExternalForm(), prefix = "jar:" + source + "!/";
        // No handler call (not even openConnection) on a mismatched outer/member URL.
        need("jar".equals(found.getProtocol()) && found.getRef() == null && found.getQuery() == null
                        && raw.startsWith(prefix) && sameEncodedMember(raw.substring(prefix.length()), path),
                "resource URL is outside the bound archive/member");
        URLConnection opened = found.openConnection();
        need(opened instanceof JarURLConnection, "non-JAR resource connection");
        JarURLConnection conn = (JarURLConnection) opened;
        conn.setUseCaches(false);
        String actualSource = conn.getJarFileURL().toExternalForm(), actualEntry = conn.getEntryName();
        need(source.equals(actualSource) && path.equals(actualEntry), "JAR connection source/member differs");
        MessageDigest digest = sha256();
        int bytes = 0;
        try (InputStream stream = conn.getInputStream()) {
            JarEntry entry = conn.getJarEntry();
            need(entry != null && !entry.isDirectory() && path.equals(entry.getName()), "unbound actual JAR entry");
            long size = entry.getSize();
            need(size >= 0 && size <= limit && size <= budget.left, "resource byte limit exceeded");
            byte[] buf = new byte[8192];
            int n;
            while ((n = stream.read(buf, 0, (int)Math.min(buf.length, size - bytes + 1))) != -1) {
                bytes += n;
                need(n > 0 && bytes <= size, "resource exceeded declared byte length");
                digest.update(buf, 0, n);
            }
            need(bytes == size, "truncated resource bytes");
        }
        budget.left -= bytes;
        return new Observation(raw, actualSource, actualEntry, hex(digest.digest()), bytes);
    }

    static String query(URLClassLoader loader, String source, String path, int limit, Budget budget)
            throws IOException {
        String slot = "getResource";
        try {
            Observation selected = readMember(loader.getResource(path), source, path, limit, budget);
            slot = "getResources";
            Enumeration<URL> found = loader.getResources(path);
            StringBuilder enumerated = new StringBuilder();
            int count = 0;
            for (;;) {
                slot = "getResources[" + (count + 1) + "]";
                if (!found.hasMoreElements()) break;
                need(count < MAX_ENUMERATION, "enumeration limit exceeded");
                Observation item = readMember(found.nextElement(), source, path, limit, budget);
                need(selected.sameContent(item), "ambiguous bytes for one archive/member");
                if (count == 0) {
                    need(selected.url.equals(item.url), "selection differs from first enumeration URL");
                } else {
                    enumerated.append(',');
                }
                enumerated.append(item.json());
                count++;
            }
            need(count != 0, "empty enumeration");
            return "{\"path\":" + quoted(path) + ",\"selected\":" + selected.json()
                    + ",\"enumerated\":[" + enumerated + "],\"count\":" + count + "}";
        } catch (IOException | RuntimeException e) {
            throw new Refusal("query " + path + " " + slot + ": " + diagnostic(e));
        }
    }

    // JSON strings below come only from the checked ASCII path/URL and pin grammar,
    // or from constants. No quote, backslash or control can enter them.
    private static String quoted(String value) { return value == null ? "null" : "\"" + value + "\""; }

    private static String run(Request request) throws Exception {
        verifyLaunch(request);
        verifyArchive(request, "before lookup");
        if (request.fixture) checkFixture(request.jar);
        StringBuilder out = new StringBuilder();
        out.append("{\"schema\":").append(quoted(request.fixture ? FIXTURE_SCHEMA : LIVE_SCHEMA))
                .append(",\"role\":").append(quoted(request.role))
                .append(",\"planSHA256\":").append(quoted(request.plan))
                .append(",\"entryReviewSHA256\":").append(quoted(request.review))
                .append(",\"inventorySHA256\":").append(quoted(request.inventory))
                .append(",\"archiveSHA256\":").append(quoted(request.archive))
                .append(",\"jdkTreeSHA256\":").append(quoted(request.jdk))
                .append(",\"policySHA256\":").append(quoted(request.policy))
                .append(",\"probeClassesSHA256\":").append(quoted(request.classesPin))
                .append(",\"view\":{\"parent\":\"bootstrap-only (null)\",\"serialProcesses\":[\"control\",\"instrumented\"]")
                .append(",\"startupArtifact\":\"isolated independent probe only\",\"routing\":")
                .append(quoted(request.fixture ? "inert local fixture only; not an isolation receipt"
                                               : "verbatim metadata; peer stat permitted, secondary archive reads denied"))
                .append(",\"workingDirectory\":").append(quoted(request.cwd.toString()))
                .append(",\"launchClasspath\":[").append(quoted(request.classes.toString()))
                .append("],\"lookupClasspath\":[").append(quoted(request.source))
                .append("]},\"queries\":[");
        String footer = "],\"footer\":{\"complete\":true,\"queryCount\":" + request.names.length + "}}\n";
        Budget budget = new Budget(MAX_QUERIED_BYTES);
        int limit = request.fixture ? MAX_FIXTURE_MEMBER : MAX_MEMBER;
        URL url = new URL(request.source);
        need(url.toExternalForm().equals(request.source), "lookup URL was rewritten");
        try (URLClassLoader loader = new URLClassLoader(new URL[]{url}, null)) {
            for (int i = 0; i < request.names.length; i++) {
                String row = query(loader, request.source, request.names[i], limit, budget);
                need(out.length() + row.length() + 1 + footer.length() <= MAX_OUTPUT,
                        "observation output byte limit at " + request.names[i]);
                if (i > 0) out.append(',');
                out.append(row);
            }
        }
        verifyArchive(request, "after lookup");
        return out.append(footer).toString();
    }

    private static String diagnostic(Exception e) {
        return e instanceof Refusal ? e.getMessage() : e.getClass().getSimpleName();
    }

    public static void main(String[] args) {
        try {
            String output = run(new Request(args, System.in));
            System.out.print(output);
            need(!System.out.checkError(), "observation stdout write failed");
        } catch (Exception e) {
            String who = args.length > 1 && role(args[1]) ? args[1] : "unbound";
            System.err.println("S5 resource reader " + who + ": " + diagnostic(e));
            System.exit(1);
        }
    }
}
