package maven

import "testing"

func TestClassify(t *testing.T) {
	type want struct {
		class                          class
		group, artifact, version, algo string
		timestamped                    bool
	}
	lang3 := "org/apache/commons/commons-lang3/3.17.0/"
	snap := "com/acme/widget/1.0-SNAPSHOT/"
	for p, w := range map[string]want{
		// Listings: a trailing "/", the root, and a last segment that names a
		// directory by the apk rule.
		"":                                  {class: classListing},
		"org/":                              {class: classListing},
		"org/apache/commons/commons-lang3":  {class: classListing},
		"org/apache/commons/commons-lang3/": {class: classListing},
		lang3[:len(lang3)-1]:                {class: classListing},
		"com/google/guava/guava/31.1-jre":   {class: classListing},
		"javax/inject/javax.inject":         {class: classListing},
		"org/hibernate/hibernate-core/6.0.0.Final": {class: classListing},
		snap[:len(snap)-1]:                         {class: classListing},
		// A file below the root that fits nothing is proxied, never stored.
		"org/apache/commons/archetype-catalog.xml":      {class: classListing},
		lang3 + "maven-metadata.xml.asc":                {class: classListing},
		lang3 + "other-3.17.0.jar":                      {class: classListing},
		lang3 + "commons-lang3-3.17.0":                  {class: classListing},
		lang3 + "commons-lang3-3.17.0.":                 {class: classListing},
		lang3 + "commons-lang3-3.17.0-.jar":             {class: classListing},
		lang3 + "commons-lang3-3.17.0-sources":          {class: classListing},
		lang3 + "commons-lang3-3.17.0.sha1":             {class: classListing},
		"commons-lang3/3.17.0/commons-lang3-3.17.0.jar": {class: classListing}, // no group segment
		snap + "widget-1.0-20260926.jar":                {class: classListing},
		snap + "widget-1.0-20260926.101500-.jar":        {class: classListing},
		snap + "widget-1.1-SNAPSHOT.jar":                {class: classListing},
		// Metadata at every level, and its computed checksums.
		"org/apache/commons/commons-lang3/maven-metadata.xml":        {class: classMetadata},
		"org/apache/maven/plugins/maven-metadata.xml":                {class: classMetadata},
		snap + "maven-metadata.xml":                                  {class: classMetadata},
		"maven-metadata.xml":                                         {class: classMetadata},
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha1":   {class: classMetadataSum, algo: "sha1"},
		"org/apache/commons/commons-lang3/maven-metadata.xml.md5":    {class: classMetadataSum, algo: "md5"},
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha256": {class: classMetadataSum, algo: "sha256"},
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha512": {class: classMetadataSum, algo: "sha512"},
		// Artifacts: a jar, a pom, a module, a classifier, an aar, a plugin
		// marker.
		lang3 + "commons-lang3-3.17.0.jar":                   {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		lang3 + "commons-lang3-3.17.0.pom":                   {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		lang3 + "commons-lang3-3.17.0.module":                {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		lang3 + "commons-lang3-3.17.0-sources.jar":           {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		lang3 + "commons-lang3-3.17.0.tar.gz":                {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		"androidx/core/core/1.13.1/core-1.13.1.aar":          {classArtifact, "androidx.core", "core", "1.13.1", "", false},
		"com/google/guava/guava/31.1-jre/guava-31.1-jre.jar": {classArtifact, "com.google.guava", "guava", "31.1-jre", "", false},
		"org/jetbrains/kotlin/jvm/org.jetbrains.kotlin.jvm.gradle.plugin/2.0.0/org.jetbrains.kotlin.jvm.gradle.plugin-2.0.0.pom": {
			classArtifact, "org.jetbrains.kotlin.jvm", "org.jetbrains.kotlin.jvm.gradle.plugin", "2.0.0", "", false},
		"junit/junit/4.13.2/junit-4.13.2.jar": {classArtifact, "junit", "junit", "4.13.2", "", false},
		// Checksums and signatures of artifacts.
		lang3 + "commons-lang3-3.17.0.jar.sha1":     {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "sha1", false},
		lang3 + "commons-lang3-3.17.0.jar.md5":      {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "md5", false},
		lang3 + "commons-lang3-3.17.0.jar.sha256":   {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "sha256", false},
		lang3 + "commons-lang3-3.17.0.jar.sha512":   {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "sha512", false},
		lang3 + "commons-lang3-3.17.0.jar.asc":      {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "asc", false},
		lang3 + "commons-lang3-3.17.0.jar.asc.sha1": {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "asc.sha1", false},
		lang3 + "commons-lang3-3.17.0.pom.asc.md5":  {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "asc.md5", false},
		// Snapshots: timestamped files are artifacts, plain ones are raw.
		snap + "widget-1.0-20260926.101500-3.jar":       {classArtifact, "com.acme", "widget", "1.0-SNAPSHOT", "", true},
		snap + "widget-1.0-20260926.101500-3-tests.jar": {classArtifact, "com.acme", "widget", "1.0-SNAPSHOT", "", true},
		snap + "widget-1.0-20260926.101500-3.pom.sha1":  {classChecksum, "com.acme", "widget", "1.0-SNAPSHOT", "sha1", true},
		snap + "widget-1.0-SNAPSHOT.jar":                {classSnapshot, "com.acme", "widget", "1.0-SNAPSHOT", "", false},
		snap + "widget-1.0-SNAPSHOT-sources.jar":        {classSnapshot, "com.acme", "widget", "1.0-SNAPSHOT", "", false},
		snap + "widget-1.0-SNAPSHOT.jar.sha1":           {classSnapshot, "com.acme", "widget", "1.0-SNAPSHOT", "sha1", false},
		// Other: the root's files and the dot directories.
		"archetype-catalog.xml":                          {class: classOther},
		"robots.txt":                                     {class: classOther},
		".meta/prefixes.txt":                             {class: classOther},
		".index/nexus-maven-repository-index.gz":         {class: classOther},
		".index/nexus-maven-repository-index.properties": {class: classOther},
		"maven-metadata.xml.asc":                         {class: classOther},
	} {
		l := classify(p)
		got := want{l.class, l.group, l.artifact, l.version, l.algo, l.timestamped}
		if got != w {
			t.Errorf("classify(%q) = %+v (%s), want %+v (%s)", p, got, got.class, w, w.class)
		}
		if l.path != p {
			t.Errorf("classify(%q).path = %q", p, l.path)
		}
	}
}

func TestPackageName(t *testing.T) {
	f := New(testDeps())
	for key, want := range map[string]string{
		"org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar":      "org.apache.commons:commons-lang3",
		"org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar.sha1": "org.apache.commons:commons-lang3",
		"com/acme/widget/1.0-SNAPSHOT/widget-1.0-SNAPSHOT.jar":                  "com.acme:widget",
		"com/acme/widget/1.0-SNAPSHOT/widget-1.0-20260926.101500-3.jar":         "com.acme:widget",
		"org/apache/commons/commons-lang3/maven-metadata.xml":                   "",
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha1":              "",
		"archetype-catalog.xml":                    "",
		"org/apache/commons/commons-lang3/3.17.0/": "",
	} {
		if got := f.PackageName(key); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestTimestampLen(t *testing.T) {
	for s, want := range map[string]int{
		"20260926.101500-3.jar":   17,
		"20260926.101500-321.jar": 19,
		"20260926.101500-.jar":    0,
		"20260926.101500-":        0,
		"2026092.101500-3.jar":    0,
		"20260926-101500-3.jar":   0,
		"20260926.10150a-3.jar":   0,
		"":                        0,
	} {
		if got := timestampLen(s); got != want {
			t.Errorf("timestampLen(%q) = %d, want %d", s, got, want)
		}
	}
}
