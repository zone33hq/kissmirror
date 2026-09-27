#!/usr/bin/env bash
# Regenerates the Maven repository tree of the offline client matrix (maven
# spec §8.1). It is run by hand, with Docker and the network, and its output
# is committed next to it, so that the test suite needs neither: `bash
# gen.sh` here, then `git add -A .`.
#
# The tree is what `mvn deploy:deploy-file` writes into a local directory:
# the Maven 2 layout, artifact- and version-level maven-metadata.xml, and the
# checksum files beside every file. Two pinned containers make it: Gradle's,
# where the Gradle plugin is compiled against the Gradle API, and Maven's,
# where the Maven plugins are compiled against the Maven API, every jar is
# built (stored, with fixed dates) and every artifact deployed.
#
# The artifacts are tiny jars that hold one text resource each, km/<name>.txt,
# which a row's Main prints, and the three plugins the rows need so that no
# plugin of Maven Central's or the Portal's is: the matrix's Maven plugin
# (km:run compiles and runs a row's project with the JDK alone), a stand-in
# for maven-dependency-plugin (the maven guide's check runs dependency:get),
# a Gradle plugin behind its plugin marker, published under the matrix's
# own plugin id and under the id the gradle guide's check applies, and a
# settings plugin under the id `gradle init` applies in settings.gradle.kts.
# Every group a row resolves its
# own artifacts under ends in the segment KMFAMILY, which the fixture server
# replaces with the row's family in paths and in the text of POMs, metadata
# and Gradle module files, so that rows running at the same time through the
# same repos fetch paths of their own (fixture/maven.go).
#
# What it writes, beside this script:
#
#   g1/   the repository before a push:
#     org/kissmirror/e2e/KMFAMILY/km-hello/1.0/     jar + pom, .sha256 .sha1 .md5;
#                                                    depends on km-data
#     org/kissmirror/e2e/KMFAMILY/km-data/1.0/      jar + pom + Gradle .module,
#                                                    .sha1 .md5 (no .sha256)
#     org/kissmirror/e2e/KMFAMILY/km-nosum/1.0/     jar + pom, no checksum file
#     androidx/kissmirror/KMFAMILY/km-core/1.0/     jar + pom, .sha256 .sha1 .md5
#                                                    (Google's layout)
#     com/acme/KMFAMILY/km-private/1.0/             jar + pom, .sha256 .sha1 .md5
#                                                    (the company repository)
#     com/acme/KMFAMILY/km-snap/1.0-SNAPSHOT/       a timestamped snapshot with its
#                                                    version-level metadata
#     org/kissmirror/plugins/km-maven-plugin/1.0/   the matrix's Maven plugin
#     org/kissmirror/plugins/km-gradle-plugin/1.0/  the Gradle plugin, .sha256 too
#     org/kissmirror/hello/org.kissmirror.hello.gradle.plugin/1.0/
#                                                    its plugin marker
#     com/github/ben-manes/...                       the plugin the gradle guide's
#                                                    check applies, a stand-in (the
#                                                    same class) behind its marker
#     org/gradle/toolchains/...                      the settings plugin gradle init
#                                                    applies (foojay-resolver-convention
#                                                    1.0.0), a stand-in behind its marker
#     org/apache/maven/plugins/maven-dependency-plugin/3.7.0/
#                                                    the dependency:get stand-in, at
#                                                    the version Maven 3.9 pins, and
#                                                    listed as the release for Maven
#                                                    4, which pins none
#     org/apache/maven/plugins/maven-metadata.xml    the group's plugin prefixes
#     org/apache/commons/commons-lang3/3.17.0/       what the check asks for, a
#                                                    stand-in as well
#   g2/   what a push changes: km-hello 1.1 and km-hello's maven-metadata.xml
#   tampered/org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.jar
#         that jar with one byte of its resource flipped, the size kept
#
# The output is deterministic: the jars are stored with fixed dates, and the
# dates deploy-file writes into maven-metadata.xml and the snapshot's
# timestamp are set to 2026-01-01 afterwards, their checksum files computed
# again.
set -euo pipefail

# The manifest-list digests, taken on 2026-09-26 with
#   docker buildx imagetools inspect <image>:<tag> --format '{{.Manifest.Digest}}'
# maven:3.9.16-eclipse-temurin-17 is the matrix's Maven 3.9 on JDK 17 row,
# and gradle:8.14.5-jdk17 its Gradle 8 row: the classes are compiled for
# Java 17, the oldest JDK of the matrix.
MAVEN_IMAGE="maven@sha256:f1ab639371711ac150c8e344bff7d39d8161c17a531b5dd653d3fa03af554807"
GRADLE_IMAGE="gradle@sha256:2f244ddbe9757a6468dc35b42bd2ce0fd8e235ed9dfb96c13058436881f4f2e9"

# The version of maven-deploy-plugin that deploys the tree (from Central, at
# generation time only).
DEPLOY_PLUGIN="org.apache.maven.plugins:maven-deploy-plugin:3.1.4"

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

case "${1:-}" in
"")
  rm -rf "$HERE/.build"
  mkdir -p "$HERE/.build"
  docker run --rm -v "$HERE:/fixture" "$GRADLE_IMAGE" bash /fixture/gen.sh --gradle
  docker run --rm -v "$HERE:/fixture" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    "$MAVEN_IMAGE" bash /fixture/gen.sh --maven
  rm -rf "$HERE/.build"
  exit 0
  ;;
--gradle)
  # ------------------------------------------------ in the Gradle container
  mkdir -p /fixture/.build/gradle-classes /fixture/.build/gradle-settings-classes
  javac -encoding UTF-8 --release 17 -cp '/opt/gradle/lib/*' -d /fixture/.build/gradle-classes \
    /fixture/src/gradle/HelloPlugin.java
  javac -encoding UTF-8 --release 17 -cp '/opt/gradle/lib/*' -d /fixture/.build/gradle-settings-classes \
    /fixture/src/gradle-settings/SettingsPlugin.java
  exit 0
  ;;
--maven) ;;
*)
  echo "usage: gen.sh" >&2
  exit 2
  ;;
esac

# ---------------------------------------------------------------- in the Maven container

export LC_ALL=C TZ=UTC
DATE=2026-01-01T00:00:00Z
WORK=/work
OUT="$WORK/out"
rm -rf "$WORK"
mkdir -p "$OUT/g1" "$WORK/jars" "$WORK/poms"

# The Maven plugins, compiled against the API of the Maven that runs them.
mkdir -p "$WORK/maven-classes"
javac -encoding UTF-8 --release 17 -cp "$MAVEN_HOME/lib/*" -d "$WORK/maven-classes" /fixture/src/maven/*.java

# jar_of NAME DIR: a stored jar of DIR's files, every date fixed.
jar_of() {
  (cd "$2" && find . -exec touch -d "$DATE" {} +)
  jar --create --no-manifest -0 --date="$DATE" --file "$WORK/jars/$1" -C "$2" .
}

# resource_jar NAME TEXT: a jar holding km/<resource>.txt with TEXT, the
# resource named after the artifact without its km- prefix.
resource_jar() {
  local name=$1 resource=$2 text=$3 dir
  dir="$WORK/src-$name"
  mkdir -p "$dir/km"
  printf '%s\n' "$text" >"$dir/km/$resource.txt"
  jar_of "$name" "$dir"
}

# pom GROUP ARTIFACT VERSION PACKAGING [DEPENDENCIES] [HEAD]: a POM with no
# parent. DEPENDENCIES is XML, HEAD is a comment line put first in the
# project, where Gradle looks for its module metadata marker.
pom() {
  local file="$WORK/poms/$2-$3.pom"
  {
    echo '<?xml version="1.0" encoding="UTF-8"?>'
    echo '<project xmlns="http://maven.apache.org/POM/4.0.0" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:schemaLocation="http://maven.apache.org/POM/4.0.0 https://maven.apache.org/xsd/maven-4.0.0.xsd">'
    [ -n "${6:-}" ] && echo "  $6"
    cat <<EOF
  <modelVersion>4.0.0</modelVersion>
  <groupId>$1</groupId>
  <artifactId>$2</artifactId>
  <version>$3</version>
  <packaging>$4</packaging>
  <description>KissMirror's offline client matrix: a fixture artifact, not the real one.</description>
EOF
    [ -n "${5:-}" ] && printf '  <dependencies>\n%s\n  </dependencies>\n' "$5"
    echo '</project>'
  } >"$file"
  echo "$file"
}

dep() {
  printf '    <dependency>\n      <groupId>%s</groupId>\n      <artifactId>%s</artifactId>\n      <version>%s</version>\n    </dependency>' "$1" "$2" "$3"
}

# deploy REPO ALGORITHMS FILE POM PACKAGING: mvn deploy:deploy-file into the
# directory REPO, with checksum files of ALGORITHMS beside every file.
deploy() {
  mvn -B -q "$DEPLOY_PLUGIN:deploy-file" -Durl="file://$1" -DrepositoryId=fixture \
    -Dfile="$3" -DpomFile="$4" -Dpackaging="$5" -DgeneratePom=false \
    -Daether.layout.maven2.checksumAlgorithms="$2" -Daether.checksums.algorithms="$2"
}

WITH_SHA256="SHA-256,SHA-1,MD5"
WITHOUT_SHA256="SHA-1,MD5"
G1="$OUT/g1"
FAMILY="org.kissmirror.e2e.KMFAMILY"

# km-data: the dependency of km-hello, with Gradle module metadata, which
# its POM announces as Gradle's publications do.
resource_jar km-data-1.0.jar data "KM-MAVEN-OK km-data 1.0"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/km-data-1.0.jar" \
  "$(pom "$FAMILY" km-data 1.0 jar "" '<!-- do_not_remove: published-with-gradle-metadata -->')" jar

# km-hello 1.0, and 1.1 for the push (below).
resource_jar km-hello-1.0.jar hello "KM-MAVEN-OK km-hello 1.0"
resource_jar km-hello-1.1.jar hello "KM-MAVEN-OK km-hello 1.1"
deploy "$G1" "$WITH_SHA256" "$WORK/jars/km-hello-1.0.jar" \
  "$(pom "$FAMILY" km-hello 1.0 jar "$(dep "$FAMILY" km-data 1.0)")" jar

# km-nosum: an artifact whose upstream publishes no checksum at all.
resource_jar km-nosum-1.0.jar nosum "KM-MAVEN-OK km-nosum 1.0"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/km-nosum-1.0.jar" "$(pom "$FAMILY" km-nosum 1.0 jar)" jar
find "$G1/org/kissmirror/e2e/KMFAMILY/km-nosum" -type f \( -name '*.sha1' -o -name '*.md5' -o -name '*.sha256' \) -delete

# km-core: an androidx-style artifact of Google's repository.
resource_jar km-core-1.0.jar core "KM-GOOGLE-OK km-core 1.0"
deploy "$G1" "$WITH_SHA256" "$WORK/jars/km-core-1.0.jar" \
  "$(pom androidx.kissmirror.KMFAMILY km-core 1.0 jar)" jar

# The company's own artifacts: a release and a timestamped snapshot.
resource_jar km-private-1.0.jar private "KM-ACME-OK km-private 1.0"
deploy "$G1" "$WITH_SHA256" "$WORK/jars/km-private-1.0.jar" \
  "$(pom com.acme.KMFAMILY km-private 1.0 jar)" jar
resource_jar km-snap-1.0-SNAPSHOT.jar snap "KM-SNAPSHOT-OK km-snap 1.0-SNAPSHOT"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/km-snap-1.0-SNAPSHOT.jar" \
  "$(pom com.acme.KMFAMILY km-snap 1.0-SNAPSHOT jar)" jar

# The stand-in for commons-lang3, which the maven guide's check fetches.
resource_jar commons-lang3-3.17.0.jar commons-lang3 "KM-MAVEN-OK commons-lang3 3.17.0 (a fixture stand-in)"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/commons-lang3-3.17.0.jar" \
  "$(pom org.apache.commons commons-lang3 3.17.0 jar)" jar

# plugin_xml GROUP ARTIFACT VERSION PREFIX MOJOS: META-INF/maven/plugin.xml.
plugin_xml() {
  cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<plugin>
  <name>$2</name>
  <description>KissMirror's offline client matrix: a fixture plugin.</description>
  <groupId>$1</groupId>
  <artifactId>$2</artifactId>
  <version>$3</version>
  <goalPrefix>$4</goalPrefix>
  <isolatedRealm>false</isolatedRealm>
  <inheritedByDefault>true</inheritedByDefault>
  <mojos>
$5
  </mojos>
  <dependencies/>
</plugin>
EOF
}

# param NAME TYPE: one <parameter> of a mojo.
param() {
  printf '        <parameter><name>%s</name><type>%s</type><required>false</required><editable>true</editable><description/></parameter>\n' "$1" "$2"
}

RUN_MOJO="    <mojo>
      <goal>run</goal>
      <description>Compiles src/main/java against the runtime classpath and runs the main class.</description>
      <requiresDependencyResolution>runtime</requiresDependencyResolution>
      <requiresProject>true</requiresProject>
      <phase>package</phase>
      <implementation>org.kissmirror.fixture.maven.RunMojo</implementation>
      <language>java</language>
      <instantiationStrategy>per-lookup</instantiationStrategy>
      <executionStrategy>once-per-session</executionStrategy>
      <threadSafe>true</threadSafe>
      <parameters>
$(param classpath java.util.List)$(param sourceDirectory java.io.File)$(param outputDirectory java.io.File)$(param buildDirectory java.io.File)$(param mainClass java.lang.String)$(param args java.lang.String)      </parameters>
      <configuration>
        <classpath implementation=\"java.util.List\" default-value=\"\${project.runtimeClasspathElements}\"/>
        <sourceDirectory implementation=\"java.io.File\" default-value=\"\${project.build.sourceDirectory}\"/>
        <outputDirectory implementation=\"java.io.File\" default-value=\"\${project.build.outputDirectory}\"/>
        <buildDirectory implementation=\"java.io.File\" default-value=\"\${project.build.directory}\"/>
        <mainClass implementation=\"java.lang.String\" default-value=\"Main\">\${km.mainClass}</mainClass>
        <args implementation=\"java.lang.String\">\${km.args}</args>
      </configuration>
    </mojo>"

GET_MOJO="    <mojo>
      <goal>get</goal>
      <description>Resolves one artifact and its POM through the configured repositories.</description>
      <requiresProject>false</requiresProject>
      <implementation>org.kissmirror.fixture.maven.GetMojo</implementation>
      <language>java</language>
      <instantiationStrategy>per-lookup</instantiationStrategy>
      <executionStrategy>once-per-session</executionStrategy>
      <threadSafe>true</threadSafe>
      <parameters>
$(param repoSession org.eclipse.aether.RepositorySystemSession)$(param remoteRepositories java.util.List)$(param artifact java.lang.String)      </parameters>
      <configuration>
        <repoSession implementation=\"org.eclipse.aether.RepositorySystemSession\" default-value=\"\${repositorySystemSession}\"/>
        <remoteRepositories implementation=\"java.util.List\" default-value=\"\${project.remoteProjectRepositories}\"/>
        <artifact implementation=\"java.lang.String\">\${artifact}</artifact>
      </configuration>
      <requirements>
        <requirement>
          <role>org.eclipse.aether.RepositorySystem</role>
          <field-name>repoSystem</field-name>
        </requirement>
      </requirements>
    </mojo>"

# maven_plugin JAR GROUP ARTIFACT VERSION PREFIX MOJOS CLASSES...
maven_plugin() {
  local jar=$1 group=$2 artifact=$3 version=$4 prefix=$5 mojos=$6 dir
  shift 6
  dir="$WORK/src-$jar"
  mkdir -p "$dir/META-INF/maven" "$dir/org/kissmirror/fixture/maven"
  plugin_xml "$group" "$artifact" "$version" "$prefix" "$mojos" >"$dir/META-INF/maven/plugin.xml"
  for c in "$@"; do
    # The class and its nested ones (RunMojo$1, the stream it tees to).
    cp "$WORK/maven-classes/org/kissmirror/fixture/maven/$c.class" \
      "$WORK/maven-classes/org/kissmirror/fixture/maven/$c"'$'*.class "$dir/org/kissmirror/fixture/maven/" 2>/dev/null ||
      cp "$WORK/maven-classes/org/kissmirror/fixture/maven/$c.class" "$dir/org/kissmirror/fixture/maven/"
  done
  jar_of "$jar" "$dir"
}

maven_plugin km-maven-plugin-1.0.jar org.kissmirror.plugins km-maven-plugin 1.0 km "$RUN_MOJO" RunMojo
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/km-maven-plugin-1.0.jar" \
  "$(pom org.kissmirror.plugins km-maven-plugin 1.0 maven-plugin)" maven-plugin

maven_plugin maven-dependency-plugin-3.7.0.jar org.apache.maven.plugins maven-dependency-plugin 3.7.0 dependency "$GET_MOJO" GetMojo
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/maven-dependency-plugin-3.7.0.jar" \
  "$(pom org.apache.maven.plugins maven-dependency-plugin 3.7.0 maven-plugin)" maven-plugin

# The Gradle plugin and its marker, as a plugin publication writes them:
# the marker is a POM whose one dependency is the plugin's jar.
dir="$WORK/src-km-gradle-plugin"
mkdir -p "$dir/META-INF/gradle-plugins"
cp -r /fixture/.build/gradle-classes/. "$dir/"
echo "implementation-class=org.kissmirror.fixture.gradle.HelloPlugin" >"$dir/META-INF/gradle-plugins/org.kissmirror.hello.properties"
jar_of km-gradle-plugin-1.0.jar "$dir"
deploy "$G1" "$WITH_SHA256" "$WORK/jars/km-gradle-plugin-1.0.jar" \
  "$(pom org.kissmirror.plugins km-gradle-plugin 1.0 jar)" jar
marker="$(pom org.kissmirror.hello org.kissmirror.hello.gradle.plugin 1.0 pom "$(dep org.kissmirror.plugins km-gradle-plugin 1.0)")"
deploy "$G1" "$WITHOUT_SHA256" "$marker" "$marker" pom

# The stand-in for the plugin the gradle guide's check applies,
# com.github.ben-manes.versions 0.51.0: the same class under that plugin id,
# behind its marker, as the Portal publishes it.
dir="$WORK/src-gradle-versions-plugin"
mkdir -p "$dir/META-INF/gradle-plugins"
cp -r /fixture/.build/gradle-classes/. "$dir/"
echo "implementation-class=org.kissmirror.fixture.gradle.HelloPlugin" >"$dir/META-INF/gradle-plugins/com.github.ben-manes.versions.properties"
jar_of gradle-versions-plugin-0.51.0.jar "$dir"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/gradle-versions-plugin-0.51.0.jar" \
  "$(pom com.github.ben-manes gradle-versions-plugin 0.51.0 jar)" jar
marker="$(pom com.github.ben-manes.versions com.github.ben-manes.versions.gradle.plugin 0.51.0 pom "$(dep com.github.ben-manes gradle-versions-plugin 0.51.0)")"
deploy "$G1" "$WITHOUT_SHA256" "$marker" "$marker" pom

# The stand-in for the settings plugin `gradle init` applies in
# settings.gradle.kts, org.gradle.toolchains.foojay-resolver-convention
# 1.0.0 (Gradle 9's; Gradle 8's init writes 0.10.0): a settings plugin of
# its own class, behind its marker, as the Portal publishes it.
dir="$WORK/src-foojay-resolver"
mkdir -p "$dir/META-INF/gradle-plugins"
cp -r /fixture/.build/gradle-settings-classes/. "$dir/"
echo "implementation-class=org.kissmirror.fixture.gradle.SettingsPlugin" >"$dir/META-INF/gradle-plugins/org.gradle.toolchains.foojay-resolver-convention.properties"
jar_of foojay-resolver-1.0.0.jar "$dir"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/foojay-resolver-1.0.0.jar" \
  "$(pom org.gradle.toolchains foojay-resolver 1.0.0 jar)" jar
marker="$(pom org.gradle.toolchains.foojay-resolver-convention org.gradle.toolchains.foojay-resolver-convention.gradle.plugin 1.0.0 pom "$(dep org.gradle.toolchains foojay-resolver 1.0.0)")"
deploy "$G1" "$WITHOUT_SHA256" "$marker" "$marker" pom

# km-data's Gradle module metadata, with the hashes of its jar, and the
# checksum files the other files have.
module_file() {
  local dir="$G1/org/kissmirror/e2e/KMFAMILY/km-data/1.0" jar=km-data-1.0.jar f
  f="$dir/km-data-1.0.module"
  local size sha512 sha256 sha1 md5
  size=$(stat -c %s "$dir/$jar")
  sha512=$(sha512sum "$dir/$jar" | cut -d' ' -f1)
  sha256=$(sha256sum "$dir/$jar" | cut -d' ' -f1)
  sha1=$(sha1sum "$dir/$jar" | cut -d' ' -f1)
  md5=$(md5sum "$dir/$jar" | cut -d' ' -f1)
  local file="{ \"name\": \"$jar\", \"url\": \"$jar\", \"size\": $size, \"sha512\": \"$sha512\", \"sha256\": \"$sha256\", \"sha1\": \"$sha1\", \"md5\": \"$md5\" }"
  cat >"$f" <<EOF
{
  "formatVersion": "1.1",
  "component": {
    "group": "$FAMILY",
    "module": "km-data",
    "version": "1.0",
    "attributes": { "org.gradle.status": "release" }
  },
  "createdBy": { "gradle": { "version": "8.14.5" } },
  "variants": [
    {
      "name": "apiElements",
      "attributes": {
        "org.gradle.category": "library",
        "org.gradle.dependency.bundling": "external",
        "org.gradle.libraryelements": "jar",
        "org.gradle.usage": "java-api"
      },
      "files": [ $file ]
    },
    {
      "name": "runtimeElements",
      "attributes": {
        "org.gradle.category": "library",
        "org.gradle.dependency.bundling": "external",
        "org.gradle.libraryelements": "jar",
        "org.gradle.usage": "java-runtime"
      },
      "files": [ $file ]
    }
  ]
}
EOF
  sha1sum "$f" | cut -d' ' -f1 | tr -d '\n' >"$f.sha1"
  md5sum "$f" | cut -d' ' -f1 | tr -d '\n' >"$f.md5"
}
module_file

# The group-level metadata of org.apache.maven.plugins, which Maven reads to
# turn the prefix of `mvn dependency:get` into a plugin, if deploy-file did
# not write it.
group_md="$G1/org/apache/maven/plugins/maven-metadata.xml"
if [ ! -f "$group_md" ]; then
  cat >"$group_md" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<metadata>
  <plugins>
    <plugin>
      <name>maven-dependency-plugin</name>
      <prefix>dependency</prefix>
      <artifactId>maven-dependency-plugin</artifactId>
    </plugin>
  </plugins>
</metadata>
EOF
  sha1sum "$group_md" | cut -d' ' -f1 | tr -d '\n' >"$group_md.sha1"
  md5sum "$group_md" | cut -d' ' -f1 | tr -d '\n' >"$group_md.md5"
fi

# g2: km-hello 1.1 deployed on a copy of g1; g2/ keeps what changed.
cp -a "$G1" "$WORK/g2-full"
deploy "$WORK/g2-full" "$WITH_SHA256" "$WORK/jars/km-hello-1.1.jar" \
  "$(pom "$FAMILY" km-hello 1.1 jar "$(dep "$FAMILY" km-data 1.0)")" jar
(cd "$WORK/g2-full" && find . -type f | sort) | while read -r f; do
  if ! cmp -s "$WORK/g2-full/$f" "$G1/$f"; then
    mkdir -p "$OUT/g2/$(dirname "$f")"
    cp "$WORK/g2-full/$f" "$OUT/g2/$f"
  fi
done

# The tampered jar: the "K" of "OK" in its stored resource made an "X".
t="$OUT/tampered/org/kissmirror/e2e/KMFAMILY/km-hello/1.0"
mkdir -p "$t"
cp "$G1/org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.jar" "$t/"
offset=$(grep -abo "KM-MAVEN-OK" "$t/km-hello-1.0.jar" | head -1 | cut -d: -f1)
printf 'X' | dd of="$t/km-hello-1.0.jar" bs=1 seek=$((offset + 10)) conv=notrunc status=none

# The resolver's own bookkeeping is not part of a repository.
find "$OUT" -name '_remote.repositories' -delete -o -name '*.lastUpdated' -delete

# Fixed dates in place of the time of the run, so that a run changes
# nothing that did not change: the metadata's lastUpdated and updated, and
# the snapshot's timestamp, in its metadata and its file names; then every
# checksum file computed again over its file.
find "$OUT" -name maven-metadata.xml -exec sed -i -E \
  -e 's#<lastUpdated>[0-9]{14}</lastUpdated>#<lastUpdated>20260101000000</lastUpdated>#' \
  -e 's#<updated>[0-9]{14}</updated>#<updated>20260101000000</updated>#' {} +
snap="$G1/com/acme/KMFAMILY/km-snap/1.0-SNAPSHOT"
ts=$(sed -n 's#.*<timestamp>\(.*\)</timestamp>.*#\1#p' "$snap/maven-metadata.xml")
for f in "$snap"/km-snap-1.0-"$ts"-1.*; do
  mv "$f" "${f/$ts/20260101.000000}"
done
sed -i "s#$ts#20260101.000000#g" "$snap/maven-metadata.xml"
find "$OUT/g1" "$OUT/g2" -type f \( -name '*.sha1' -o -name '*.md5' -o -name '*.sha256' \) | while read -r c; do
  case "$c" in
  *.sha1) sha1sum "${c%.sha1}" ;;
  *.md5) md5sum "${c%.md5}" ;;
  *.sha256) sha256sum "${c%.sha256}" ;;
  esac | cut -d' ' -f1 | tr -d '\n' >"$c"
done

rm -rf /fixture/g1 /fixture/g2 /fixture/tampered
cp -r "$OUT/g1" "$OUT/g2" "$OUT/tampered" /fixture/
chown -R "$HOST_UID:$HOST_GID" /fixture/g1 /fixture/g2 /fixture/tampered
