package org.kissmirror.fixture.gradle;

import org.gradle.api.Plugin;
import org.gradle.api.initialization.Settings;

/**
 * A settings plugin of the matrix (maven spec §8.1), published under the id
 * and version of the one `gradle init` writes into settings.gradle.kts,
 * org.gradle.toolchains.foojay-resolver-convention 1.0.0: Gradle resolves it
 * while the settings script runs, before settingsEvaluated, which is where
 * the init script must already route the Plugin Portal to the mirror. It
 * prints a line a row asserts, which the real plugin never would, so that a
 * row sees the stand-in loaded through the mirror.
 */
public class SettingsPlugin implements Plugin<Settings> {
    @Override
    public void apply(Settings settings) {
        System.out.println("KM-SETTINGS-PLUGIN-OK " + settings.getRootProject().getName());
    }
}
