package org.tron.tools.vmoracle;

import java.util.Collections;
import org.tron.common.parameter.CommonParameter;
import org.tron.core.vm.JumpTable;
import org.tron.core.vm.OperationRegistry;

// Compiled against the same upstream entry points as this release's VMActuator.
final class NativeAPI {
  private NativeAPI() {}

  static void allowNativeActuators() {
    CommonParameter.getInstance().setActuatorSet(Collections.emptySet());
  }

  static JumpTable transactionTable() {
    return OperationRegistry.getTable();
  }
}
