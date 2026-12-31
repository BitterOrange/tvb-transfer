import java.nio.file.Files;
import java.nio.file.Path;
import java.security.KeyStore;
import java.security.PrivateKey;
import java.security.Signature;

/**
 * Signs a file with the TV app's key, so that "tvb-transfer update" can verify
 * a release. Run as: java SignFile.java FILE; writes FILE.sig. The key never
 * leaves the keystore in a readable form.
 */
class SignFile {
    public static void main(String[] args) throws Exception {
        char[] storePassword = System.getenv("LIVE_LAUNCHER_KEYSTORE_PASSWORD").toCharArray();
        String keyPassword = System.getenv("LIVE_LAUNCHER_KEY_PASSWORD");
        KeyStore store = KeyStore.getInstance(
            Path.of(System.getenv("LIVE_LAUNCHER_KEYSTORE")).toFile(), storePassword);
        PrivateKey key = (PrivateKey) store.getKey(System.getenv("LIVE_LAUNCHER_KEY_ALIAS"),
            keyPassword == null || keyPassword.isEmpty() ? storePassword : keyPassword.toCharArray());
        if (key == null) {
            throw new IllegalStateException("The keystore has no such key.");
        }
        Signature signature = Signature.getInstance("SHA256withRSA");
        signature.initSign(key);
        signature.update(Files.readAllBytes(Path.of(args[0])));
        Files.write(Path.of(args[0] + ".sig"), signature.sign());
    }
}
