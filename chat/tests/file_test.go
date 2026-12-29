package tests

import (
	"bytes"
	"crypto/rand"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
)

func TestEmbeddedImageAndFileAttachments(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	imgBytes := tinyPNG(t, 8, 6, color.RGBA{R: 12, G: 180, B: 240, A: 255})
	docBytes := []byte("confidential bounce specification contents 0123456789")

	fromAlice := alice.Mark()
	fromBob := bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "check these out", []chat.OutgoingAttachment{
			{
				Name:   "photo.png",
				Size:   int64(len(imgBytes)),
				Reader: io.NopCloser(bytes.NewReader(imgBytes)),
				Image:  &chat.ImageInfo{Width: 8, Height: 6},
			},
			{
				Name:   "spec.txt",
				Size:   int64(len(docBytes)),
				Reader: io.NopCloser(bytes.NewReader(docBytes)),
			},
		}, id)
	})

	sent := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentDirectMessage) bool {
		return ev.Text == "check these out"
	})
	assert.Equal(t, 1, len(sent.ImageAttachments))
	assert.Equal(t, 1, len(sent.FileAttachments))

	recv := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.DisplayDirectMessage) bool {
		return ev.ID == sent.ID
	})
	assert.Equal(t, 1, len(recv.ImageAttachments))
	assert.Equal(t, 1, len(recv.FileAttachments))

	imgID := recv.ImageAttachments[0].ID
	docID := recv.FileAttachments[0].ID

	// Embedded files auto-download on the recipient.
	if !bob.Engine().FileDownloaded(imgID) {
		awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.FileCompleted) bool {
			return ev.ID == imgID
		})
	}
	if !bob.Engine().FileDownloaded(docID) {
		awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.FileCompleted) bool {
			return ev.ID == docID
		})
	}
	assert.True(t, bob.Engine().FileEmbedded(imgID))
	assert.True(t, bob.Engine().FileEmbedded(docID))

	// GetFileData and OpenFile(ReadAt) decrypt transparently; GetFilePath refuses blobs.
	gotImg, err := bob.Engine().GetFileData(imgID)
	assert.NoError(t, err)
	assert.Equal(t, imgBytes, gotImg)

	gotDoc, err := bob.Engine().GetFileData(docID)
	assert.NoError(t, err)
	assert.Equal(t, docBytes, gotDoc)

	reader, err := bob.Engine().OpenFile(docID)
	assert.NoError(t, err)
	defer reader.Close()
	assert.Equal(t, int64(len(docBytes)), reader.Size())
	slice := make([]byte, 10)
	n, err := reader.ReadAt(slice, 13)
	assert.NoError(t, err)
	assert.Equal(t, 10, n)
	assert.Equal(t, docBytes[13:23], slice)

	_, err = bob.Engine().GetFilePath(docID)
	assert.IsError(t, err, chat.ErrFileInBlobs)

	// Blobs on disk do not contain the plaintext document contents.
	blobEntries, err := os.ReadDir(filepath.Join(bob.platform.ConfigDirectory, "blobs"))
	assert.NoError(t, err)
	assert.True(t, len(blobEntries) >= 2)
	for _, entry := range blobEntries {
		raw, readErr := os.ReadFile(filepath.Join(bob.platform.ConfigDirectory, "blobs", entry.Name()))
		assert.NoError(t, readErr)
		assert.False(t, bytes.Contains(raw, docBytes))
	}
}

func TestLargeFileDownloadToDiskAndInPlacePartial(t *testing.T) {
	t.Parallel()
	// Size just over EmbeddedFileLimit (20 MiB + 1 KiB) so it is served from Source in place.
	const largeSize = chat.EmbeddedFileLimit + 1024
	payload := make([]byte, largeSize)
	_, err := rand.Read(payload)
	assert.NoError(t, err)

	for _, inPlace := range []bool{false, true} {
		name := "DesktopPartialRename"
		if inPlace {
			name = "AndroidInPlacePartial"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mesh := newTestMesh()
			alice := newUser(t, mesh, "Alice")
			bob := newUser(t, mesh, "Bob")
			bob.files.InPlace = inPlace
			addContact(t, alice, bob)

			srcDir, err := os.MkdirTemp("", "bounce-large-src-*")
			assert.NoError(t, err)
			t.Cleanup(func() { _ = os.RemoveAll(srcDir) })

			srcPath := filepath.Join(srcDir, "archive.bin")
			assert.NoError(t, os.WriteFile(srcPath, payload, 0600))

			fromBob := bob.Mark()
			alice.MustAction(t, func(id chat.ID) {
				alice.Engine().SendDirectMessage(bob.UserID(), "big file", []chat.OutgoingAttachment{
					{
						Name:   "archive.bin",
						Size:   largeSize,
						Source: srcPath,
					},
				}, id)
			})

			recv := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.DisplayDirectMessage) bool {
				return ev.Text == "big file"
			})
			assert.Equal(t, 1, len(recv.FileAttachments))
			fileID := recv.FileAttachments[0].ID
			assert.False(t, bob.Engine().FileEmbedded(fileID))
			assert.False(t, bob.Engine().FileDownloaded(fileID))

			// Sender keeps serving from the user's file path, not blobs/.
			senderPath, err := alice.Engine().GetFilePath(fileID)
			assert.NoError(t, err)
			assert.Equal(t, srcPath, senderPath)

			// Recipient downloads straight to chosen destination on disk.
			dstPath := filepath.Join(srcDir, "downloaded.bin")
			fromBob = bob.Mark()
			bob.Engine().DownloadFileToDisk(fileID, dstPath)
			awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.FileCompleted) bool {
				return ev.ID == fileID
			})

			assert.True(t, bob.Engine().FileDownloaded(fileID))
			gotPath, err := bob.Engine().GetFilePath(fileID)
			assert.NoError(t, err)
			assert.Equal(t, dstPath, gotPath)

			downloaded, err := os.ReadFile(dstPath)
			assert.NoError(t, err)
			assert.Equal(t, payload, downloaded)

			if inPlace {
				assert.Equal(t, 0, len(bob.files.Renamed))
			} else {
				assert.True(t, len(bob.files.Renamed) >= 1)
			}

			// Clearing history removes the record and calls FileStore.Release on sender's external location.
			fromAlice := alice.Mark()
			alice.MustAction(t, func(id chat.ID) {
				alice.Engine().ClearDMChatHistory(bob.UserID(), id)
			})
			awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateDMClearHistory) bool {
				return ev.Thread == bob.UserID()
			})
			assert.True(t, alice.files.HasReleased(srcPath))
			// User's original file is untouched.
			_, statErr := os.Stat(srcPath)
			assert.NoError(t, statErr)
		})
	}
}

func TestEmptyAttachmentRejected(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	// A message with no text and only an empty attachment is refused.
	res := alice.DoAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "", []chat.OutgoingAttachment{
			{
				Name:   "empty.txt",
				Size:   0,
				Reader: io.NopCloser(bytes.NewReader(nil)),
			},
		}, id)
	})
	assert.False(t, res.OK)
	assert.True(t, res.Error != "")
}
