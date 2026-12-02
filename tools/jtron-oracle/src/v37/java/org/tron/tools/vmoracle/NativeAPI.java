package org.tron.tools.vmoracle;

import org.tron.core.vm.JumpTable;
import org.tron.core.vm.OperationRegistry;

// Compiled against the same upstream entry points as this release's VMActuator.
final class NativeAPI {
  private NativeAPI() {}

  static void allowNativeActuators() {
    // v37 removed the actuator allow-list; the native registry is unconditional.
  }

  static JumpTable transactionTable() {
    return OperationRegistry.prepareAndGetTable(false);
  }
}
