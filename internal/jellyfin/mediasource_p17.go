package jellyfin

// stampDirectPlaySourceFieldsP17 sets the MediaSourceInfo fields that official
// Jellyfin 10.10.7 always emits for a direct-play File source. Evidence: the
// checked-in golden p17_client_flow PlaybackInfo captures (p17-playbackinfo-empty,
// p17-playbackinfo-null, p17-playbackinfo-query-overrides-body) all emit exactly
// "HasSegments": false, "UseMostCompatibleTranscodingProfile": false and
// "RequiredHttpHeaders": {} alongside the fields Tektifin already sends.
//
// The stamped values are true statements about Tektifin sources, not filler:
// Tektifin never serves HLS segments, never transcodes, and its file sources
// require no HTTP headers.
//
// TranscodingSubProtocol is deliberately NOT stamped: every capture showing
// "http" also had SupportsTranscoding=true, while Tektifin sources always report
// SupportsTranscoding=false, so its wire value under that configuration is
// PROBE-NEEDED rather than invented.
func stampDirectPlaySourceFieldsP17(msi *MediaSourceInfo) {
	msi.HasSegments = false
	msi.UseMostCompatibleTranscodingProfile = false
	if msi.RequiredHttpHeaders == nil {
		msi.RequiredHttpHeaders = map[string]string{}
	}
}
