package diagnostics

func VolumeStatus(references int, refCount int64) string {
	if references > 0 || refCount > 0 {
		return "used"
	}
	if refCount == 0 {
		return "unused"
	}
	return "suspected-unused"
}
