import java.io.ByteArrayInputStream;
import java.io.FilterInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.JarURLConnection;
import java.net.URL;
import java.net.URLClassLoader;
import java.net.URLConnection;
import java.net.URLStreamHandler;
import java.nio.charset.StandardCharsets;
import java.util.Arrays;
import java.util.Collections;
import java.util.Enumeration;
import java.util.jar.JarEntry;
import java.util.jar.JarFile;

/** Memory-only URL/stream doubles, never on the reader's launch classpath. */
final class ReaderTests {
    private static final String SOURCE = "file:/in-memory/control.jar";
    private static final String PEER = "file:/in-memory/instrumented.jar";
    private static final String PATH = "g12/fixture/value.txt";
    private static final String ENCODED = "g12/fixture/%76alue.txt";

    private static void check(boolean ok, String condition) {
        if (!ok) throw new AssertionError(condition);
    }

    private static final class Member extends URLStreamHandler {
        final URL url;
        final byte[] bytes;
        final int length;
        final String connectionSource, connectionMember;
        int connections, streams, closes, bytesRead;

        Member(String url, String body, int length, String connectionSource, String connectionMember)
                throws IOException {
            this.url = new URL(null, url, this);
            this.bytes = body.getBytes(StandardCharsets.US_ASCII);
            this.length = length;
            this.connectionSource = connectionSource;
            this.connectionMember = connectionMember;
        }

        @Override protected URLConnection openConnection(URL outer) throws IOException {
            connections++;
            return new JarURLConnection(outer) {
                @Override public URL getJarFileURL() {
                    try {
                        return new URL(connectionSource);
                    } catch (IOException e) {
                        throw new AssertionError(e);
                    }
                }
                @Override public String getEntryName() { return connectionMember; }
                @Override public void connect() { throw new AssertionError("unexpected connect"); }
                @Override public JarFile getJarFile() { throw new AssertionError("unexpected file"); }
                @Override public JarEntry getJarEntry() {
                    JarEntry e = new JarEntry(connectionMember);
                    e.setSize(length);
                    return e;
                }
                @Override public InputStream getInputStream() {
                    check(!getUseCaches(), "reader must not cache the connection");
                    streams++;
                    return new FilterInputStream(new ByteArrayInputStream(bytes)) {
                        @Override public int read(byte[] b, int off, int len) throws IOException {
                            int n = in.read(b, off, len);
                            if (n > 0) bytesRead += n;
                            return n;
                        }
                        @Override public void close() throws IOException {
                            closes++;
                            super.close();
                        }
                    };
                }
            };
        }
    }

    private static Member member(String source, String encoded, String payload, int size) throws IOException {
        return new Member("jar:" + source + "!/" + encoded, payload, size, source, PATH);
    }

    private static String observe(URL first, Enumeration<URL> items, long budget) throws IOException {
        try (URLClassLoader loader = new URLClassLoader(new URL[0], null) {
            @Override public URL getResource(String name) { check(PATH.equals(name), "selected path"); return first; }
            @Override public Enumeration<URL> getResources(String name) {
                check(PATH.equals(name), "enumerated path");
                return items;
            }
        }) {
            return S5ResourceReader.query(loader, SOURCE, PATH, 1024, new S5ResourceReader.Budget(budget));
        }
    }

    private static Enumeration<URL> urls(URL... items) {
        return Collections.enumeration(Arrays.asList(items));
    }

    private static void reject(String expected, URL first, Enumeration<URL> items, long budget) throws IOException {
        try {
            observe(first, items, budget);
            throw new AssertionError("reader accepted " + expected);
        } catch (S5ResourceReader.Refusal e) {
            check(e.getMessage().contains(PATH + " " + expected), e.getMessage());
            System.out.println("REJECT " + e.getMessage());
        }
    }

    public static void main(String[] args) throws IOException {
        Member good = member(SOURCE, PATH, "abc", 3);
        Member encoded = member(SOURCE, ENCODED, "abc", 3);
        String row = observe(good.url, urls(good.url, encoded.url, good.url), 12);
        check(good.streams == 3 && encoded.streams == 1 && good.closes == 3 && encoded.closes == 1,
                "selected and three enumerated streams are independently opened and closed");
        System.out.println("ORDERED " + row);

        Member peer = member(PEER, PATH, "abc", 3);
        reject("getResource: resource URL is outside", peer.url, urls(peer.url), 32);
        reject("getResources[2]: resource URL is outside", good.url, urls(good.url, peer.url), 32);
        check(peer.connections == 0 && peer.streams == 0 && peer.bytesRead == 0,
                "identical peer bytes must not get an openConnection or a stream");
        Member wrongPath = member(SOURCE, "g12/fixture/%6fther.txt", "abc", 3);
        reject("getResource: resource URL is outside", wrongPath.url, urls(), 32);
        check(wrongPath.connections == 0, "wrong raw member must never be opened");
        Member suffix = member(SOURCE, PATH + "#fragment", "abc", 3);
        reject("getResource: resource URL is outside", suffix.url, urls(), 32);
        check(suffix.connections == 0, "fragment must never be opened");
        Member connectionPeer = new Member(good.url.toExternalForm(), "abc", 3, PEER, PATH);
        reject("getResource: JAR connection source/member differs", connectionPeer.url, urls(), 32);
        Member connectionOther = new Member(good.url.toExternalForm(), "abc", 3, SOURCE, PATH + ".other");
        reject("getResources[2]: JAR connection source/member differs", good.url, urls(good.url, connectionOther.url), 32);
        check(connectionPeer.connections == 1 && connectionPeer.streams == 0
                        && connectionOther.connections == 1 && connectionOther.streams == 0,
                "connection fields must be checked before getting a stream");
        System.out.println("OPENS peer=0 wrongMember=0 fragment=0 mismatchedConnectionStreams=0");

        Member shortMember = member(SOURCE, PATH, "a", 3);
        reject("getResource: truncated resource bytes", shortMember.url, urls(), 32);
        check(shortMember.closes == 1, "truncated stream not closed");
        Member longMember = member(SOURCE, PATH, "abc", 1);
        reject("getResource: resource exceeded declared byte length", longMember.url, urls(), 32);
        check(longMember.bytesRead == 2 && longMember.closes == 1, "length overrun detection exceeded +1 budget");
        Member largeMember = member(SOURCE, PATH, "abc", 1025);
        reject("getResource: resource byte limit exceeded", largeMember.url, urls(), 2048);
        check(largeMember.bytesRead == 0 && largeMember.closes == 1, "large resource consumed bytes");
        reject("getResources[1]: resource byte limit exceeded", good.url, urls(good.url), 5);

        Member changed = member(SOURCE, PATH, "abd", 3);
        reject("getResources[2]: ambiguous bytes", good.url, urls(good.url, changed.url), 32);
        reject("getResources[1]: selection differs", good.url, urls(encoded.url, good.url), 32);
        reject("getResources[1]: empty enumeration", good.url, urls(), 32);
        reject("getResource: missing resource", null, urls(), 32);
        Enumeration<URL> interrupted = new Enumeration<URL>() {
            int count;
            @Override public boolean hasMoreElements() {
                if (count != 0) throw new IllegalStateException("modeled interruption");
                return true;
            }
            @Override public URL nextElement() { count++; return good.url; }
        };
        reject("getResources[2]: IllegalStateException", good.url, interrupted, 32);
        int before = good.streams;
        reject("getResources[65]: enumeration limit exceeded", good.url,
                Collections.enumeration(Collections.nCopies(65, good.url)), 1024);
        check(good.streams == before + 65, "enumeration excess was opened");
        System.out.println("PASS memory-only reader cases");
    }
}
