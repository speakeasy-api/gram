// Package moderepo holds the queries over project_chat_transcript_modes. They
// are apart from the other queries of the store because every read and write
// of a chat message runs one, on whatever connection it already holds. Being
// internal, nothing but transcriptstore can change a project's mode.
package moderepo
