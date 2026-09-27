package org.kissmirror.fixture.maven;

import java.util.List;

import org.apache.maven.plugin.Mojo;
import org.apache.maven.plugin.MojoExecutionException;
import org.apache.maven.plugin.logging.Log;
import org.eclipse.aether.RepositorySystem;
import org.eclipse.aether.RepositorySystemSession;
import org.eclipse.aether.artifact.DefaultArtifact;
import org.eclipse.aether.repository.RemoteRepository;
import org.eclipse.aether.resolution.ArtifactRequest;
import org.eclipse.aether.resolution.ArtifactResolutionException;
import org.eclipse.aether.resolution.ArtifactResult;

/**
 * The fixture's stand-in for maven-dependency-plugin's dependency:get (maven
 * spec §8.1): the maven guide's check runs `mvn dependency:get`, and the real
 * plugin and its dependencies are some twenty megabytes of Maven Central
 * that the offline matrix does not carry. It resolves the POM and the file
 * of -Dartifact=<groupId>:<artifactId>:<version>[:<extension>] with Maven's
 * own resolver, through the repositories Maven was configured with (the
 * mirror of settings.xml), as the real goal does; it does not follow
 * dependencies, which the fixture's stand-in artifacts have none of.
 */
public class GetMojo implements Mojo {
    private Log log;

    private RepositorySystem repoSystem;
    private RepositorySystemSession repoSession;
    private List<RemoteRepository> remoteRepositories;
    private String artifact;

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
        if (artifact == null || artifact.isBlank()) {
            throw new MojoExecutionException("km: -Dartifact=<groupId>:<artifactId>:<version> is required");
        }
        String[] parts = artifact.split(":");
        if (parts.length < 3 || parts.length > 4) {
            throw new MojoExecutionException("km: -Dartifact is <groupId>:<artifactId>:<version>[:<extension>], not " + artifact);
        }
        String extension = parts.length == 4 ? parts[3] : "jar";
        log.info("Resolving " + parts[0] + ":" + parts[1] + ":" + extension + ":" + parts[2]);
        for (String ext : new String[] {"pom", extension}) {
            ArtifactRequest request = new ArtifactRequest(
                    new DefaultArtifact(parts[0], parts[1], ext, parts[2]), remoteRepositories, null);
            try {
                ArtifactResult result = repoSystem.resolveArtifact(repoSession, request);
                log.info("km: resolved " + result.getArtifact() + " from " + result.getRepository());
            } catch (ArtifactResolutionException e) {
                throw new MojoExecutionException("km: " + e.getMessage(), e);
            }
        }
    }
}
