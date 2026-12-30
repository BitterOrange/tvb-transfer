package io.github.bitterorange.livelauncher.player

/** One audio track of the current stream. */
data class AudioTrack(val label: String, val language: String, val isDefault: Boolean, val index: Int)

/** The viewer's choice, stored by description because the stream may reorder tracks. */
data class AudioPreference(val label: String, val language: String, val index: Int) {
    /** Null means "leave it to the stream's default track". */
    fun resolve(tracks: List<AudioTrack>): AudioTrack? {
        if (tracks.size < 2) return null
        return tracks.singleOrNull { label.isNotEmpty() && it.label == label && it.language == language }
            ?: tracks.singleOrNull { label.isNotEmpty() && it.label == label }
            ?: tracks.singleOrNull { language.isNotEmpty() && it.language == language }
            // Without any description the position is the only thing left.
            ?: tracks.getOrNull(index)?.takeIf { label.isEmpty() && language.isEmpty() }
    }
}
