package org.tron.tools.vmoracle;

// TIP-2935 is not present in the v35 compatibility reference.
final class HistoryHashProbe {
  static Object run(OracleTypes.HistoryInput in) {
    throw new UnsupportedOperationException("TIP-2935 requires the v37 reference");
  }

  private HistoryHashProbe() {}
}
