package confmap

// MergePatch applies an RFC 7396 JSON Merge Patch to a deep copy of target and
// returns the result; target and patch are never modified. A nil patch value
// deletes the key, nested objects merge recursively, and arrays and scalars
// replace the target value wholesale. A non-object target value under a patch
// object is treated as an empty object.
//
// Only object patches are supported; decode a JSON patch into map[string]any
// (preferably with json.Number) before calling.
func MergePatch(target, patch map[string]any) map[string]any {
	return MergePatchInPlace(DeepClone(target), patch)
}

// MergePatchInPlace applies an RFC 7396 JSON Merge Patch directly to target
// without an upfront full-tree DeepClone and returns it. A nil target starts
// from an empty object. Callers must own target exclusively. Values taken from
// patch are cloned, so later changes to patch never alias the result.
func MergePatchInPlace(target, patch map[string]any) map[string]any {
	if target == nil {
		target = make(map[string]any, len(patch))
	}
	for k, pv := range patch {
		if pv == nil {
			delete(target, k)
			continue
		}
		if pm, ok := pv.(map[string]any); ok {
			tm, _ := target[k].(map[string]any)
			target[k] = MergePatchInPlace(tm, pm)
			continue
		}
		target[k] = CloneValue(pv)
	}
	return target
}
