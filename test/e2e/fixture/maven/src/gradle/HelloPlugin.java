package org.kissmirror.fixture.gradle;

import org.gradle.api.Plugin;
import org.gradle.api.Project;

/**
 * The Gradle plugin of the matrix (maven spec §8.1): what a row's
 * `plugins { id("org.kissmirror.hello") version "1.0" }` resolves through
 * the gradle-plugins repo, its marker first, then this jar. It adds the task
 * kmHello, which prints a line a row asserts, so that a row sees the plugin
 * loaded and applied, not only downloaded.
 */
public class HelloPlugin implements Plugin<Project> {
    @Override
    public void apply(Project project) {
        String name = project.getName();
        project.getTasks().register("kmHello", task -> task.doLast(t -> System.out.println("KM-GRADLE-PLUGIN-OK " + name)));
    }
}
