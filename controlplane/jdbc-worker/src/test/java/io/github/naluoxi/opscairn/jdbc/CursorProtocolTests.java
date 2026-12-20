package io.github.naluoxi.opscairn.jdbc;

import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.DataInputStream;
import java.io.DataOutputStream;
import java.nio.charset.StandardCharsets;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.TimeUnit;

/** Unknown cursor handles must be rejected without killing the shared worker. */
final class CursorProtocolTests {
  private CursorProtocolTests() {}

  private static byte[] frame(DataInputStream input) throws Exception {
    int size = input.readInt();
    if (size < 47 || size > 2 * 1024 * 1024) throw new AssertionError("invalid frame");
    byte[] data = new byte[size];
    input.readFully(data);
    return data;
  }

  static void run() throws Exception {
    Process child = new ProcessBuilder(System.getProperty("java.home") + "/bin/java",
        "-cp", System.getProperty("java.class.path"), Worker.class.getName(),
        "00000000000000000000000000000000").start();
    try (DataInputStream input = new DataInputStream(child.getInputStream());
        DataOutputStream output = new DataOutputStream(child.getOutputStream())) {
      CompletableFuture<Void> replies = CompletableFuture.runAsync(() -> {
        try {
          frame(input); // READY
          for (int i = 0; i < 2; i++) {
            DataInputStream response = new DataInputStream(new ByteArrayInputStream(frame(input)));
            response.readFully(new byte[47]);
            int size = response.readInt();
            if (size != "jdbc_conflict".length()) throw new AssertionError("cursor rejection");
            byte[] text = new byte[size];
            response.readFully(text);
            if (!new String(text, StandardCharsets.UTF_8).equals("jdbc_conflict")) {
              throw new AssertionError("unknown cursor was not rejected");
            }
          }
        } catch (Exception error) {
          throw new RuntimeException(error);
        }
      });
      for (int operation : new int[] {12, 13}) {
        ByteArrayOutputStream bytes = new ByteArrayOutputStream();
        DataOutputStream request = new DataOutputStream(bytes);
        request.writeInt(0x4f434a57);
        request.writeShort(7);
        request.write(new byte[16]);
        request.writeLong(operation);
        request.writeByte(operation);
        request.writeLong(1);
        request.writeLong(1);
        request.writeLong(1);
        if (operation == 12) request.writeLong(1);
        output.writeInt(bytes.size());
        output.write(bytes.toByteArray());
        output.flush();
      }
      replies.get(10, TimeUnit.SECONDS);
    } finally {
      child.destroy();
      if (!child.waitFor(3, TimeUnit.SECONDS)) child.destroyForcibly();
    }
    System.out.println("Cursor protocol dispatch passed: fetch/close reject unknown handles without worker loss");
  }
}
