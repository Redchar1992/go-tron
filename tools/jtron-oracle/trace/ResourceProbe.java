import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.JarURLConnection;
import java.net.URI;
import java.net.URL;
import java.net.URLClassLoader;
import java.nio.charset.StandardCharsets;
import java.nio.file.DirectoryStream;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.Base64;
import java.util.Enumeration;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.zip.ZipEntry;
import java.util.zip.ZipFile;

/** G03: JVM resource URL lookup on tiny, inert G03 fixtures only. Java 8 API. */
public final class ResourceProbe {
  private static final String FORMAT = "g03-fixture-resource-v1";
  private static final String PARENT = "bootstrap-only";
  private static final int MAX_JAR = 16 * 1024;
  private static final int MAX_MEMBER = 2048;

  private ResourceProbe() {}

  private static void need(boolean ok, String message) throws IOException {
    if (!ok) {
      throw new IOException(message);
    }
  }

  private static Path regular(Path p, long limit) throws IOException {
    need(Files.isRegularFile(p, LinkOption.NOFOLLOW_LINKS) && p.equals(p.toRealPath()),
        "not a plain file at the expected path: " + p.getFileName());
    need(Files.size(p) <= limit, "oversized input: " + p.getFileName());
    return p;
  }

  private static byte[] bounded(InputStream in, int limit) throws IOException {
    ByteArrayOutputStream out = new ByteArrayOutputStream();
    byte[] buf = new byte[1024];
    int n;
    while ((n = in.read(buf)) != -1) {
      need(out.size() + n <= limit, "oversized fixture resource");
      out.write(buf, 0, n);
    }
    return out.toByteArray();
  }

  private static String hex(byte[] bytes) {
    char[] out = new char[bytes.length * 2];
    String symbols = "0123456789abcdef";
    for (int i = 0; i < bytes.length; i++) {
      out[i * 2] = symbols.charAt((bytes[i] & 255) >>> 4);
      out[i * 2 + 1] = symbols.charAt(bytes[i] & 15);
    }
    return new String(out);
  }

  private static String sha(byte[] data) throws Exception {
    return hex(MessageDigest.getInstance("SHA-256").digest(data));
  }

  private static String shaFile(Path file, long limit) throws Exception {
    MessageDigest hash = MessageDigest.getInstance("SHA-256");
    try (InputStream in = Files.newInputStream(regular(file, limit))) {
      byte[] buf = new byte[64 * 1024];
      long count = 0;
      int n;
      while ((n = in.read(buf)) != -1) {
        count += n;
        need(count <= limit, "input exceeded digest budget");
        hash.update(buf, 0, n);
      }
    }
    return hex(hash.digest());
  }

  private static String jdkPin(Path path, String expected, long maxBytes) throws Exception {
    String actual = shaFile(path, maxBytes);
    need(actual.equals(expected), "JDK component SHA-256 mismatch: " + path.getFileName());
    return actual;
  }

  private static void inertText(byte[] bytes) throws IOException {
    for (byte b : bytes) {
      need((b >= 32 && b <= 126) || b == '\n' || b == '\r' || b == '\t',
          "fixture member is not inert ASCII text");
    }
  }

  private static void verifyFixture(Path jar, Set<String> names) throws Exception {
    try (ZipFile zip = new ZipFile(jar.toFile())) {
      need(zip.size() > 0 && zip.size() <= 32, "unsupported fixture member count");
      Enumeration<? extends ZipEntry> entries = zip.entries();
      while (entries.hasMoreElements()) {
        ZipEntry e = entries.nextElement();
        // No manifest Class-Path, JarIndex, executable class, or unknown entry
        // can be admitted to this resource-only fixture loader.
        need(names.contains(e.getName()) && !e.isDirectory() && e.getMethod() == ZipEntry.STORED
            && e.getSize() >= 0 && e.getSize() <= MAX_MEMBER, "unapproved fixture entry: " + e.getName());
        try (InputStream in = zip.getInputStream(e)) {
          byte[] bytes = bounded(in, MAX_MEMBER);
          need(bytes.length == e.getSize(), "fixture entry length mismatch");
          inertText(bytes);
        }
      }
    }
  }

  private static void row(StringBuilder out, String... fields) {
    for (int i = 0; i < fields.length; i++) {
      if (i > 0) {
        out.append('\t');
      }
      out.append(fields[i]);
    }
    out.append('\n');
  }

  private static void occurrence(StringBuilder out, String tag, URL url, String[] query,
                                 List<Path> origins, List<String> ids) throws Exception {
    need("jar".equals(url.getProtocol()) && url.toExternalForm().startsWith("jar:file:"),
        "unknown or non-local resource URL");
    JarURLConnection conn = (JarURLConnection) url.openConnection();
    conn.setUseCaches(false);
    URI jar = conn.getJarFileURL().toURI();
    need("file".equals(jar.getScheme()) && jar.getRawAuthority() == null &&
        jar.getQuery() == null && jar.getFragment() == null, "non-local resource origin");
    Path source = Paths.get(jar);
    int index = origins.indexOf(source);
    need(index >= 0 && source.equals(source.toRealPath()), "resource escaped pinned classpath");
    need(query[2].equals(conn.getEntryName()), "resource URL selected a different entry");
    byte[] bytes;
    try (InputStream in = conn.getInputStream()) {
      bytes = bounded(in, MAX_MEMBER);
    }
    inertText(bytes);
    row(out, tag, Integer.toString(index), ids.get(index), conn.getEntryName(),
        Integer.toString(bytes.length), sha(bytes),
        "service".equals(query[1]) ? Base64.getEncoder().encodeToString(bytes) : "-");
  }

  private static String run(String[] args) throws Exception {
    need(args.length == 3 && ("control".equals(args[1]) || "instrumented".equals(args[1]))
        && args[2].matches("[0-9a-f]{64}"), "usage: ResourceProbe FIXTURE_DIR ROLE PLAN_SHA256");
    Path root = Paths.get(args[0]);
    need(root.isAbsolute() && root.equals(root.toRealPath()), "expected canonical fixture root");
    Path dir = root.resolve(args[1]);
    Path classes = root.resolve("probe-classes");
    need(classes.toString().equals(System.getProperty("java.class.path")) &&
        ResourceProbe.class.getClassLoader() == ClassLoader.getSystemClassLoader() &&
        System.getProperty("java.system.class.loader") == null &&
        classes.equals(Paths.get(ResourceProbe.class.getProtectionDomain().getCodeSource()
            .getLocation().toURI()).toRealPath()), "unexpected launch classpath or probe loader");
    Path probe = classes.resolve("ResourceProbe.class");
    try (DirectoryStream<Path> files = Files.newDirectoryStream(classes)) {
      for (Path file : files) {
        need(file.equals(probe), "probe classpath contains an extra file");
      }
    }

    byte[] plan;
    try (InputStream in = Files.newInputStream(regular(dir.resolve("plan.tsv"), 8192))) {
      plan = bounded(in, 8192);
    }
    String pin = sha(plan);
    need(pin.equals(args[2]), "fixture plan SHA-256 mismatch");
    inertText(plan);
    String[] lines = new String(plan, StandardCharsets.US_ASCII).split("\n", -1);
    String[] header = lines[0].split("\t", -1);
    need(header.length == 9 && "PLAN".equals(header[0]) && FORMAT.equals(header[1]) &&
        args[1].equals(header[2]) && PARENT.equals(header[3]) && lines[lines.length - 1].isEmpty(),
        "invalid fixture plan header");
    String javaVersion = System.getProperty("java.version");
    need(javaVersion.equals(header[4]), "unexpected Java version");
    Path home = Paths.get(System.getProperty("java.home")).toRealPath();
    Path modules = home.resolve("lib/modules");
    Path jdk = "jre".equals(home.getFileName().toString()) ? home.getParent() : home;
    Path image = Files.isRegularFile(modules) ? modules : home.resolve("lib/rt.jar");
    String releaseSha = jdkPin(jdk.resolve("release"), header[5], 64 * 1024);
    String javaSha = jdkPin(jdk.resolve("bin/java"), header[6], 8 * 1024 * 1024);
    String imageSha = jdkPin(image, header[7], 384L * 1024 * 1024);
    String probeSha = shaFile(probe, 64 * 1024);
    need(probeSha.equals(header[8]), "probe class SHA-256 mismatch");

    List<String[]> artifacts = new ArrayList<>();
    List<String[]> queries = new ArrayList<>();
    Set<String> names = new HashSet<>();
    Set<String> distinctIds = new HashSet<>();
    for (int i = 1; i < lines.length - 1; i++) {
      String[] cols = lines[i].split("\t", -1);
      need(cols.length == 3, "invalid fixture plan row");
      if ("A".equals(cols[0])) {
        need(queries.isEmpty() && artifacts.size() < 4 && cols[1].matches("[a-z][a-z0-9-]{0,15}") &&
            distinctIds.add(cols[1]) && cols[2].matches("[0-9a-f]{64}"), "invalid ordered fixture artifact");
        artifacts.add(cols);
      } else {
        String path = cols[2];
        boolean service = path.matches("META-INF/services/g03\\.fixture\\.[A-Za-z][A-Za-z0-9]{0,47}");
        boolean resource = path.matches("g03/fixture/[A-Za-z0-9][A-Za-z0-9_-]{0,47}\\.(txt|class)");
        need("Q".equals(cols[0]) && queries.size() < 16 && names.add(path) &&
            ((service && "service".equals(cols[1])) || (resource &&
              (path.endsWith(".class") ? "class-resource" : "resource").equals(cols[1]))),
            "request outside fixture resource namespace");
        queries.add(cols);
      }
    }
    need(!artifacts.isEmpty() && !queries.isEmpty(), "empty fixture classpath or query set");

    StringBuilder out = new StringBuilder();
    row(out, "RESULT", FORMAT, args[1], pin, PARENT, javaVersion, releaseSha, javaSha, imageSha, probeSha,
        "runtimeVerified=false");
    List<Path> origins = new ArrayList<>();
    List<String> ids = new ArrayList<>();
    List<URL> urls = new ArrayList<>();
    for (String[] a : artifacts) {
      Path jar = dir.resolve(a[1] + ".jar");
      String digest = shaFile(jar, MAX_JAR);
      need(digest.equals(a[2]), "fixture artifact SHA-256 mismatch: " + a[1]);
      verifyFixture(jar, names);
      origins.add(jar);
      ids.add(a[1]);
      urls.add(jar.toUri().toURL());
      row(out, "A", a[1], digest);
    }

    try (URLClassLoader loader = new URLClassLoader(urls.toArray(new URL[0]), null)) {
      need(loader.getParent() == null, "unexpected probe parent");
      for (String[] q : queries) {
        row(out, "Q", q[1], q[2]);
        URL first = loader.getResource(q[2]);
        if (first == null) {
          row(out, "S", "-");
        } else {
          occurrence(out, "S", first, q, origins, ids);
        }
        Enumeration<URL> found = loader.getResources(q[2]);
        int count = 0;
        while (found.hasMoreElements()) {
          need(++count <= 16, "unexpected resource occurrence budget");
          occurrence(out, "E", found.nextElement(), q, origins, ids);
        }
        row(out, "N", Integer.toString(count));
      }
    }
    // Detect fixture changes across URL reads; never infer origins from ordinals alone.
    for (int i = 0; i < origins.size(); i++) {
      need(shaFile(origins.get(i), MAX_JAR).equals(artifacts.get(i)[2]), "fixture changed during lookup");
    }
    row(out, "DONE", Integer.toString(queries.size()));
    return out.toString();
  }

  public static void main(String[] args) {
    try {
      System.out.print(run(args));
    } catch (Exception error) {
      System.err.println("G03 fixture FAIL: " + error.getMessage());
      System.exit(1);
    }
  }
}
