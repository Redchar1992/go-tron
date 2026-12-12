package org.tron.tools.vmoracle;

import com.google.gson.Gson;
import com.google.gson.GsonBuilder;
import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.io.PrintWriter;
import java.nio.charset.StandardCharsets;
import java.util.LinkedHashMap;
import java.util.Map;
import org.tron.common.args.GenesisBlock;
import org.tron.common.parameter.CommonParameter;

/** Persistent NDJSON entry point for the java-tron differential VM oracle. */
public final class JtronOracleMain {

  private JtronOracleMain() {
  }

  public static void main(String[] args) throws Exception {
    CommonParameter.getInstance().setDebug(true);
    CommonParameter.getInstance().genesisBlock = GenesisBlock.getDefault();

    Gson gson = new GsonBuilder().disableHtmlEscaping().create();
    BufferedReader input = new BufferedReader(
        new InputStreamReader(System.in, StandardCharsets.UTF_8));
    PrintWriter output = new PrintWriter(System.out, true);

    String line;
    while ((line = input.readLine()) != null) {
      if (line.trim().isEmpty()) {
        continue;
      }
      try {
        OracleTypes.Request request = gson.fromJson(line, OracleTypes.Request.class);
        if (request != null && "ping".equals(request.method)) {
          Map<String, String> pong = new LinkedHashMap<>();
          pong.put("status", "ok");
          pong.put("javaTronRevision", System.getProperty("javaTronRevision", "unknown"));
          pong.put("javaVersion", System.getProperty("java.version"));
          pong.put("javaTronVersion", System.getProperty("javaTronVersion", "unknown"));
          output.println(gson.toJson(pong));
          continue;
        }
        if (request != null && "storageRow".equals(request.method)) {
          output.println(gson.toJson(StorageOracle.lookup(request.storageRow)));
        } else if (request != null && "permissions".equals(request.method)) {
          output.println(gson.toJson(org.tron.core.db.PermissionProbe.run(request.permissions)));
        } else if (request != null && "commonAdmission".equals(request.method)) {
          output.println(gson.toJson(org.tron.core.db.CommonAdmissionProbe.run(request.commonAdmission)));
        } else if (request != null && "rewards".equals(request.method)) {
          output.println(gson.toJson(org.tron.core.db.RewardProbe.run(request.rewards)));
        } else if (request != null && "txIndex".equals(request.method)) {
          output.println(gson.toJson(org.tron.core.db.TransactionIndexProbe.run(request.txIndex)));
        } else if (request != null && "historyHash".equals(request.method)) {
          output.println(gson.toJson(HistoryHashProbe.run(request.historyHash)));
        } else if (request != null && "headers".equals(request.method)) {
          output.println(gson.toJson(org.tron.core.db.HeaderAdmissionProbe.run(request.headers)));
        } else if (request != null && "delegation".equals(request.method)) {
          output.println(gson.toJson(DelegationOracle.run(request.delegation)));
        } else if (request != null && "bandwidth".equals(request.method)) {
          output.println(gson.toJson(BandwidthOracle.run(request.wire)));
        } else {
          output.println(gson.toJson(OracleExecutor.execute(request)));
        }
      } catch (Throwable error) {
        Map<String, String> failure = new LinkedHashMap<>();
        failure.put("error", error.getClass().getSimpleName() + ": " + safeMessage(error));
        output.println(gson.toJson(failure));
      }
    }
  }

  private static String safeMessage(Throwable error) {
    return error.getMessage() == null ? "no message" : error.getMessage();
  }
}
