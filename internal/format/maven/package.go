package maven

// PackageName is the package a key belongs to, for the index (§5.3):
// groupId:artifactId for an artifact, its checksum and signature files and
// a snapshot's files; "" for metadata, listings and other files.
func (f *Format) PackageName(key string) string { return classify(key).packageName() }

// packageName is groupId:artifactId for an artifact path (§5.3), "" for any
// other: the name the index lists the file under, and what the deny list
// matches beside the path.
func (l location) packageName() string {
	switch l.class {
	case classArtifact, classChecksum, classSnapshot:
		return l.group + ":" + l.artifact
	}
	return ""
}
