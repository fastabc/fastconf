package confmap

// MergePatch applies an RFC 7396 JSON Merge Patch to a deep copy of target and
// returns the result; target and patch are never modified. A nil patch value
// deletes the key, nested objects merge recursively, and arrays and scalars
// replace the target value wholesale. A non-object target value under a patch
// object is treated as an empty object.
//
// Only object patches are supported; a nil top-level patch denotes an empty
// object (no edits), not a JSON null document. Decode JSON with UseNumber
// to preserve numeric precision. As in DeepClone, the supported mutable
// containers are map[string]any and []any; other Go types are opaque leaves.
// In an object member, a nil map or slice of these types represents JSON null.
func MergePatch(target, patch map[string]any) map[string]any {
	return MergePatchInPlace(DeepClone(target), patch)
}

// MergePatchInPlace applies an RFC 7396 JSON Merge Patch directly to target
// without an upfront full-tree DeepClone and returns it. A nil target starts
// from an empty object. Callers must own the target tree exclusively; it
// must not share mutable containers with patch. JSON-shaped containers taken
// from patch are cloned.
func MergePatchInPlace(target, patch map[string]any) map[string]any {
	if target == nil {
		target = make(map[string]any, len(patch))
	}
	for k, pv := range patch {
		switch v := pv.(type) {
		case nil:
			delete(target, k)
		case map[string]any:
			if v == nil {
				delete(target, k)
				continue
			}
			tm, _ := target[k].(map[string]any)
			target[k] = MergePatchInPlace(tm, v)
		case []any:
			if v == nil {
				delete(target, k)
				continue
			}
			target[k] = CloneValue(v)
		default:
			target[k] = v
		}
	}
	return target
}
