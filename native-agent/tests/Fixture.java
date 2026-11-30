import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.nio.file.Files;
import java.nio.file.Path;

public class Fixture {
    public static void main(String[] args) throws Exception {
        String name = System.getProperty("user.name");
        Runtime.getRuntime().addShutdownHook(new Thread(() -> {
            try {
                Files.writeString(Path.of("shutdown.txt"), name);
            } catch (Exception e) {
                throw new RuntimeException(e);
            }
        }));
        System.out.println("ready " + name);
        var input = new BufferedReader(new InputStreamReader(System.in));
        for (String line; (line = input.readLine()) != null; ) {
            if (line.equals("crash")) Runtime.getRuntime().halt(23);
            if (line.equals("memory-pressure")) {
                var buffers = new java.util.ArrayList<java.nio.ByteBuffer>();
                for (int i = 0; i < 36; i++)
                    buffers.add(java.nio.ByteBuffer.allocateDirect(8 * 1024 * 1024));
                java.lang.ref.Reference.reachabilityFence(buffers);
            }
            if (line.startsWith("load ")) {
                long end = System.nanoTime() + 3_000_000_000L;
                while (System.nanoTime() < end) Thread.onSpinWait();
            }
            System.out.println("echo " + name + " " + line);
        }
    }
}
