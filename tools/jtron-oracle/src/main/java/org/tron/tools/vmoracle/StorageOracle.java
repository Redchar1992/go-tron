package org.tron.tools.vmoracle;

import java.util.LinkedHashMap;
import java.util.Map;
import java.util.concurrent.atomic.AtomicReference;
import org.bouncycastle.util.encoders.Hex;
import org.mockito.Mockito;
import org.tron.common.runtime.vm.DataWord;
import org.tron.core.capsule.StorageRowCapsule;
import org.tron.core.store.StorageRowStore;
import org.tron.core.vm.program.Storage;

/** Observe the original Storage's database request, not a reimplementation of compose(). */
final class StorageOracle {
  static final class Input {
    String address;
    String slot;
    String trxHash;
    String value;
    int version;
  }

  static Map<String, String> lookup(Input input) {
    StorageRowStore store = Mockito.mock(StorageRowStore.class);
    AtomicReference<byte[]> nativeKey = new AtomicReference<>();
    Mockito.when(store.get(Mockito.any(byte[].class))).thenAnswer(call -> {
      nativeKey.set(call.getArgument(0));
      return new StorageRowCapsule(Hex.decode(input.value));
    });
    Storage storage = new Storage(Hex.decode(input.address), store);
    storage.setContractVersion(input.version);
    if (input.trxHash != null && !input.trxHash.isEmpty()) {
      storage.generateAddrHash(Hex.decode(input.trxHash));
    }
    DataWord word = storage.getValue(new DataWord(Hex.decode(input.slot)));
    Map<String, String> result = new LinkedHashMap<>();
    result.put("nativeKey", Hex.toHexString(nativeKey.get()));
    result.put("word", Hex.toHexString(word.getData()));
    return result;
  }

  private StorageOracle() {}
}
