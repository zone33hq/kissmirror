package org.kissmirror.fixture.maven;

import java.io.File;
import java.io.IOException;
import java.io.PrintStream;
import java.lang.reflect.Method;
import java.net.URL;
import java.net.URLClassLoader;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.stream.Stream;
import javax.tools.JavaCompiler;
import javax.tools.ToolProvider;

import org.apache.maven.plugin.Mojo;
import org.apache.maven.plugin.MojoExecutionException;
import org.apache.maven.plugin.logging.Log;

/**
 * The goal km:run of the matrix's own Maven plugin (maven spec §8.1): it
 * builds the row's project with nothing but the JDK, so that a Maven row
 * needs no plugin of Maven Central's. It compiles src/main/java against the
 * runtime classpath Maven resolved through the mirror, then runs the main
 * class with the arguments configured, and writes what it printed to
 * target/km-run.txt as well, where a Dockerfile row reads it back.
 *
 * Its fields are set by Maven from META-INF/maven/plugin.xml, which gen.sh
 * writes: the plugin has no dependency of its own, and Maven provides the
 * API it is compiled against.
 */
public class RunMojo implements Mojo {
    private Log log;

    private List<String> classpath;
    private File sourceDirectory;
    private File outputDirectory;
    private File buildDirectory;
    private String mainClass;
    private String args;

    @Override
    public void setLog(Log log) {
        this.log = log;
    }

    @Override
    public Log getLog() {
        return log;
    }

    @Override
    public void execute() throws MojoExecutionException {
        try {
            List<String> sources = new ArrayList<>();
            if (sourceDirectory.isDirectory()) {
                try (Stream<Path> walk = Files.walk(sourceDirectory.toPath())) {
                    walk.filter(p -> p.toString().endsWith(".java")).forEach(p -> sources.add(p.toString()));
                }
            }
            Files.createDirectories(outputDirectory.toPath());
            List<URL> urls = new ArrayList<>();
            StringBuilder cp = new StringBuilder();
            for (String element : classpath) {
                urls.add(new File(element).toURI().toURL());
                if (cp.length() > 0) {
                    cp.append(File.pathSeparator);
                }
                cp.append(element);
                log.info("km: classpath " + new File(element).getName());
            }
            if (!sources.isEmpty()) {
                JavaCompiler javac = ToolProvider.getSystemJavaCompiler();
                if (javac == null) {
                    throw new MojoExecutionException("km: no Java compiler: run Maven on a JDK");
                }
                List<String> javacArgs = new ArrayList<>(List.of("-d", outputDirectory.getPath(), "-cp", cp.toString()));
                javacArgs.addAll(sources);
                if (javac.run(null, null, null, javacArgs.toArray(new String[0])) != 0) {
                    throw new MojoExecutionException("km: compilation failed");
                }
            }
            PrintStream stdout = System.out;
            java.io.ByteArrayOutputStream captured = new java.io.ByteArrayOutputStream();
            PrintStream tee = new PrintStream(new java.io.OutputStream() {
                @Override
                public void write(int b) {
                    stdout.write(b);
                    captured.write(b);
                }

                @Override
                public void write(byte[] b, int off, int len) {
                    stdout.write(b, off, len);
                    captured.write(b, off, len);
                }
            }, true, StandardCharsets.UTF_8);
            try (URLClassLoader loader = new URLClassLoader(urls.toArray(new URL[0]), ClassLoader.getPlatformClassLoader())) {
                Method main = loader.loadClass(mainClass).getMethod("main", String[].class);
                String[] argv = args == null || args.isBlank() ? new String[0] : args.trim().split("\\s+");
                System.setOut(tee);
                try {
                    main.invoke(null, (Object) argv);
                } finally {
                    System.setOut(stdout);
                }
            }
            Files.createDirectories(buildDirectory.toPath());
            Files.write(buildDirectory.toPath().resolve("km-run.txt"), captured.toByteArray());
        } catch (IOException | ReflectiveOperationException e) {
            throw new MojoExecutionException("km: " + e, e);
        }
    }
}
