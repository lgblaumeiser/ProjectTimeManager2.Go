package backup_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/backup"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/sqlite"
)

func openStore(t *testing.T) domain.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "backup.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.(interface{ Close() error }).Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func snapshot(t *testing.T, store domain.Store, user domain.UserID) ([]domain.Activity, []domain.Booking) {
	t.Helper()
	ctx := context.Background()
	var activities []domain.Activity
	var bookings []domain.Booking
	if err := store.Read(ctx, func(repo domain.Repository) (err error) {
		activities, err = repo.ListActivities(ctx, user, true)
		if err != nil {
			return err
		}
		bookings, err = repo.ListAllBookings(ctx, user)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return activities, bookings
}

func TestRestoreRoundTripAndIsolation(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	end := domain.MinuteOfDay(1440)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		alice, err := repo.CreateActivity(ctx, "alice", domain.Activity{ProjectName: "Project", ActivityName: "Hidden", ProjectID: "P1", ActivityID: "A1", Hidden: true})
		if err != nil {
			return err
		}
		secondAlice, err := repo.CreateActivity(ctx, "alice", domain.Activity{ProjectName: "Other project", ActivityName: "Visible", ProjectID: "P2", ActivityID: "A2"})
		if err != nil {
			return err
		}
		bob, err := repo.CreateActivity(ctx, "bob", domain.Activity{ActivityName: "Bob"})
		if err != nil {
			return err
		}
		for _, booking := range []domain.Booking{
			{Day: "2026-12-29", Start: 1380, End: &end, ActivityID: alice.ID, Comment: "night"},
			{Day: "2026-12-29", Start: 1390, ActivityID: secondAlice.ID, Comment: "open overlap"},
		} {
			if _, err := repo.CreateBooking(ctx, "alice", booking); err != nil {
				return err
			}
		}
		_, err = repo.CreateBooking(ctx, "bob", domain.Booking{Day: "2026-12-30", Start: 0, ActivityID: bob.ID, Comment: "private"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	aliceActivities, aliceBookings := snapshot(t, store, "alice")
	bobActivities, bobBookings := snapshot(t, store, "bob")
	service := backup.New(store)
	archive, err := service.Export(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []domain.UserID{"carol", "alice"} {
		if err := service.Restore(ctx, user, archive); err != nil {
			t.Fatalf("restore %s: %v", user, err)
		}
		activities, bookings := snapshot(t, store, user)
		if len(activities) != 2 || len(bookings) != 2 {
			t.Fatalf("%s: activities=%+v bookings=%+v", user, activities, bookings)
		}
		mappedIDs := make(map[int64]int64)
		for index := range activities {
			if activities[index].ID == aliceActivities[index].ID {
				t.Fatalf("%s: activity IDs were not remapped", user)
			}
			mappedIDs[aliceActivities[index].ID] = activities[index].ID
		}
		for index := range bookings {
			if bookings[index].ID == aliceBookings[index].ID || bookings[index].ActivityID != mappedIDs[aliceBookings[index].ActivityID] {
				t.Fatalf("%s: invalid activity remapping: %+v", user, bookings[index])
			}
			bookings[index].ID = aliceBookings[index].ID
			bookings[index].ActivityID = aliceBookings[index].ActivityID
		}
		for index := range activities {
			activities[index].ID = aliceActivities[index].ID
		}
		if !reflect.DeepEqual(activities, aliceActivities) || !reflect.DeepEqual(bookings, aliceBookings) {
			t.Fatalf("%s: data changed: %+v %+v", user, activities, bookings)
		}
	}
	gotActivities, gotBookings := snapshot(t, store, "bob")
	if !reflect.DeepEqual(gotActivities, bobActivities) || !reflect.DeepEqual(gotBookings, bobBookings) {
		t.Fatalf("other user changed: %+v %+v", gotActivities, gotBookings)
	}
}

func TestExportRestoreWithoutTempDirectory(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	comment := "<&> \"quoted\" \u2028 \u2029"
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		activity, err := repo.CreateActivity(ctx, "source", domain.Activity{ActivityName: "<work & rest>"})
		if err != nil {
			return err
		}
		_, err = repo.CreateBooking(ctx, "source", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID, Comment: comment})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "does-not-exist"))
	service := backup.New(store)
	archive, err := service.Export(ctx, "source")
	if err != nil {
		t.Fatalf("export without temporary directory: %v", err)
	}
	if err := service.Restore(ctx, "target", archive); err != nil {
		t.Fatalf("restore without temporary directory: %v", err)
	}
	activities, bookings := snapshot(t, store, "target")
	if len(activities) != 1 || len(bookings) != 1 || activities[0].ActivityName != "<work & rest>" || bookings[0].Comment != comment || bookings[0].ActivityID != activities[0].ID {
		t.Fatalf("roundtrip lost data or references: %+v %+v", activities, bookings)
	}
}

func TestLargeBackupRoundTripAndRollback(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	largeText := strings.Repeat("a", 1024*1024)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		activity, err := repo.CreateActivity(ctx, "source", domain.Activity{ActivityName: "large"})
		if err != nil {
			return err
		}
		if _, err := repo.CreateBooking(ctx, "source", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID, Comment: largeText}); err != nil {
			return err
		}
		_, err = repo.CreateActivity(ctx, "target", domain.Activity{ActivityName: "original"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	service := backup.New(store)
	archive, err := service.Export(ctx, "source")
	if err != nil {
		t.Fatalf("export large valid data: %v", err)
	}
	before, _ := snapshot(t, store, "target")
	injected := errors.New("injected booking failure")
	if err := backup.New(failingStore{Store: store, err: injected}).Restore(ctx, "target", archive); !errors.Is(err, injected) {
		t.Fatalf("expected injected failure, got %v", err)
	}
	after, _ := snapshot(t, store, "target")
	if !reflect.DeepEqual(before, after) {
		t.Fatal("failed restore changed target data")
	}
	if err := service.Restore(ctx, "target", archive); err != nil {
		t.Fatalf("restore large valid data: %v", err)
	}
	activities, bookings := snapshot(t, store, "target")
	if len(activities) != 1 || len(bookings) != 1 || bookings[0].ActivityID != activities[0].ID || bookings[0].Comment != largeText {
		t.Fatal("large backup roundtrip lost data or references")
	}
}

func TestExportRejectsDataExceedingMemoryLimit(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		activity, err := repo.CreateActivity(ctx, "source", domain.Activity{ActivityName: "large"})
		if err != nil {
			return err
		}
		_, err = repo.CreateBooking(ctx, "source", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID, Comment: strings.Repeat("a", 33*1024*1024)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.New(store).Export(ctx, "source"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected validation error for data exceeding memory limit, got %v", err)
	}
}

func TestExportStableAcrossIDRemapping(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		for index := 0; index < 12; index++ {
			activity, err := repo.CreateActivity(ctx, "other", domain.Activity{ActivityName: fmt.Sprint(index)})
			if err != nil {
				return err
			}
			if _, err := repo.CreateBooking(ctx, "other", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID}); err != nil {
				return err
			}
		}
		activity, err := repo.CreateActivity(ctx, "source", domain.Activity{ActivityName: "source"})
		if err != nil {
			return err
		}
		_, err = repo.CreateBooking(ctx, "source", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID, Comment: "preserved"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	service := backup.New(store)
	original, err := service.Export(ctx, "source")
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []domain.UserID{"empty", "other", "source"} {
		if err := service.Restore(ctx, user, original); err != nil {
			t.Fatalf("restore %s: %v", user, err)
		}
		reexported, err := service.Export(ctx, user)
		if err != nil {
			t.Fatalf("export %s: %v", user, err)
		}
		if !bytes.Equal(original, reexported) {
			t.Fatalf("archive changed after restoring %s: original %d bytes, reexported %d bytes", user, len(original), len(reexported))
		}
	}
}

func zipEntries(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, content := range entries {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestRestoreRejectsInconsistentLocalZIPHeaderWithoutChangingData(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		_, err := repo.CreateActivity(ctx, "alice", domain.Activity{ActivityName: "original"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	beforeActivities, beforeBookings := snapshot(t, store, "alice")
	valid := zipEntries(t, map[string]string{"backup.json": `{"version":1,"activities":[],"bookings":[]}`})
	for _, mutation := range []struct {
		name  string
		apply func([]byte)
	}{
		{"filename", func(data []byte) { copy(data[30:], "evilxx.json") }},
		{"flags", func(data []byte) { data[6] ^= 8 }},
		{"method", func(data []byte) { data[8] ^= 1 }},
		{"name length", func(data []byte) { binary.LittleEndian.PutUint16(data[26:], 65535) }},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			forged := bytes.Clone(valid)
			mutation.apply(forged)
			if err := backup.New(store).Restore(ctx, "alice", forged); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("expected validation error, got %v", err)
			}
			activities, bookings := snapshot(t, store, "alice")
			if !reflect.DeepEqual(activities, beforeActivities) || !reflect.DeepEqual(bookings, beforeBookings) {
				t.Fatal("forged archive changed existing data")
			}
		})
	}
}

func TestRestoreAcceptsZIPWithAndWithoutDataDescriptor(t *testing.T) {
	for _, content := range [][]byte{[]byte(`{"version":1,"activities":[],"bookings":[]}`), jsonWithCRC(t, 0)} {
		for _, descriptor := range []bool{false, true} {
			for _, method := range []uint16{zip.Store, zip.Deflate} {
				t.Run(fmt.Sprintf("crc=%08x/descriptor=%t/method=%d", crc32.ChecksumIEEE(content), descriptor, method), func(t *testing.T) {
					var buffer bytes.Buffer
					writer := zip.NewWriter(&buffer)
					var entry io.Writer
					var err error
					payload := content
					if descriptor {
						entry, err = writer.CreateHeader(&zip.FileHeader{Name: "backup.json", Method: method})
					} else {
						if method == zip.Deflate {
							var compressed bytes.Buffer
							compressor, err := flate.NewWriter(&compressed, flate.DefaultCompression)
							if err != nil {
								t.Fatal(err)
							}
							if _, err := compressor.Write(content); err != nil {
								t.Fatal(err)
							}
							if err := compressor.Close(); err != nil {
								t.Fatal(err)
							}
							payload = compressed.Bytes()
						}
						entry, err = writer.CreateRaw(&zip.FileHeader{Name: "backup.json", Method: method, CRC32: crc32.ChecksumIEEE(content), CompressedSize64: uint64(len(payload)), UncompressedSize64: uint64(len(content))})
					}
					if err != nil {
						t.Fatal(err)
					}
					if _, err := entry.Write(payload); err != nil {
						t.Fatal(err)
					}
					if err := writer.Close(); err != nil {
						t.Fatal(err)
					}
					if got := binary.LittleEndian.Uint16(buffer.Bytes()[6:])&8 != 0; got != descriptor {
						t.Fatalf("fixture descriptor flag = %t, want %t", got, descriptor)
					}
					if err := backup.New(openStore(t)).Restore(context.Background(), "alice", buffer.Bytes()); err != nil {
						t.Fatalf("valid ZIP rejected: %v", err)
					}
				})
			}
		}
	}
}

func jsonWithCRC(t *testing.T, target uint32) []byte {
	t.Helper()
	content := []byte(`{"version":1,"activities":[],"bookings":[]}` + strings.Repeat(" ", 64))
	baseCRC := crc32.ChecksumIEEE(content)
	var basis [32]uint32
	var choices [32]uint64
	for index := 0; index < 64; index++ {
		content[len(content)-64+index] = '\t'
		delta := crc32.ChecksumIEEE(content) ^ baseCRC
		content[len(content)-64+index] = ' '
		choice := uint64(1) << index
		for bit := 31; bit >= 0; bit-- {
			if delta&(uint32(1)<<bit) == 0 {
				continue
			}
			if basis[bit] == 0 {
				basis[bit], choices[bit] = delta, choice
				break
			}
			delta ^= basis[bit]
			choice ^= choices[bit]
		}
	}
	delta := baseCRC ^ target
	var choice uint64
	for bit := 31; bit >= 0; bit-- {
		if delta&(uint32(1)<<bit) != 0 {
			if basis[bit] == 0 {
				t.Fatal("could not construct CRC fixture")
			}
			delta ^= basis[bit]
			choice ^= choices[bit]
		}
	}
	for index := 0; index < 64; index++ {
		if choice&(uint64(1)<<index) != 0 {
			content[len(content)-64+index] = '\t'
		}
	}
	if got := crc32.ChecksumIEEE(content); got != target {
		t.Fatalf("fixture CRC = %08x", got)
	}
	return content
}

func TestRestoreAcceptsSignedAndUnsignedDescriptors(t *testing.T) {
	for _, target := range []uint32{0, 0x08074b50} {
		content := jsonWithCRC(t, target)
		for _, method := range []uint16{zip.Store, zip.Deflate} {
			for _, signed := range []bool{false, true} {
				t.Run(fmt.Sprintf("crc=%08x/method=%d/signed=%t", target, method, signed), func(t *testing.T) {
					var buffer bytes.Buffer
					writer := zip.NewWriter(&buffer)
					entry, err := writer.CreateHeader(&zip.FileHeader{Name: "backup.json", Method: method})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := entry.Write(content); err != nil {
						t.Fatal(err)
					}
					if err := writer.Close(); err != nil {
						t.Fatal(err)
					}
					data := buffer.Bytes()
					if !signed {
						central := int(binary.LittleEndian.Uint32(data[len(data)-6:]))
						data = append(bytes.Clone(data[:central-16]), data[central-12:]...)
						binary.LittleEndian.PutUint32(data[len(data)-6:], uint32(central-4))
					}
					if err := backup.New(openStore(t)).Restore(context.Background(), "alice", data); err != nil {
						t.Fatalf("valid descriptor rejected: %v", err)
					}
				})
			}
		}
	}
}

func TestRestoreZIPExtraFields(t *testing.T) {
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, err := writer.CreateHeader(&zip.FileHeader{Name: "backup.json", Method: zip.Store, Extra: []byte{1, 0, 0, 0}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte(`{"version":1,"activities":[],"bookings":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		localID   byte
		centralID byte
		valid     bool
	}{
		{"ZIP64 in both", 1, 1, false},
		{"ZIP64 local", 1, 2, false},
		{"ZIP64 central", 2, 1, false},
		{"other extra", 2, 2, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := bytes.Clone(buffer.Bytes())
			central := int(binary.LittleEndian.Uint32(data[len(data)-6:]))
			data[30+len("backup.json")] = test.localID
			data[central+46+len("backup.json")] = test.centralID
			err := backup.New(transactionFailureStore{}).Restore(context.Background(), "alice", data)
			if test.valid {
				if err == nil || err.Error() != "validation must finish before transaction" {
					t.Fatalf("valid extra did not reach transaction: %v", err)
				}
			} else if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("ZIP64 extra reached transaction: %v", err)
			}
		})
	}
}

func TestRestoreRejectsContradictoryZIPMetadataBeforeTransaction(t *testing.T) {
	ctx := context.Background()
	content := []byte(`{"version":1,"activities":[],"bookings":[]}`)
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, err := writer.CreateRaw(&zip.FileHeader{Name: "backup.json", Method: zip.Store, CRC32: crc32.ChecksumIEEE(content), CompressedSize64: uint64(len(content)), UncompressedSize64: uint64(len(content))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	withoutDescriptor := buffer.Bytes()
	withDescriptor := zipEntries(t, map[string]string{"backup.json": string(content)})
	central := int(binary.LittleEndian.Uint32(withDescriptor[len(withDescriptor)-6:]))
	unsigned := append(bytes.Clone(withDescriptor[:central-16]), withDescriptor[central-12:]...)
	binary.LittleEndian.PutUint32(unsigned[len(unsigned)-6:], uint32(central-4))
	trailingDeflate := func(base []byte, descriptorSize int, extra []byte) []byte {
		central := int(binary.LittleEndian.Uint32(base[len(base)-6:]))
		endOfContent := central - descriptorSize
		data := append(bytes.Clone(base[:endOfContent]), extra...)
		data = append(data, base[endOfContent:]...)
		central += len(extra)
		compressedSize := binary.LittleEndian.Uint32(data[central+20:]) + uint32(len(extra))
		binary.LittleEndian.PutUint32(data[central+20:], compressedSize)
		binary.LittleEndian.PutUint32(data[len(data)-6:], uint32(central))
		if descriptorSize == 0 {
			binary.LittleEndian.PutUint32(data[18:], compressedSize)
		} else {
			binary.LittleEndian.PutUint32(data[central-8:], compressedSize)
		}
		return data
	}
	deflateWithoutDescriptor := append(bytes.Clone(withDescriptor[:central-16]), withDescriptor[central:]...)
	central -= 16
	binary.LittleEndian.PutUint32(deflateWithoutDescriptor[len(deflateWithoutDescriptor)-6:], uint32(central))
	binary.LittleEndian.PutUint16(deflateWithoutDescriptor[6:], binary.LittleEndian.Uint16(deflateWithoutDescriptor[6:])&^8)
	binary.LittleEndian.PutUint16(deflateWithoutDescriptor[central+8:], binary.LittleEndian.Uint16(deflateWithoutDescriptor[central+8:])&^8)
	copy(deflateWithoutDescriptor[14:26], deflateWithoutDescriptor[central+16:central+28])
	central = int(binary.LittleEndian.Uint32(withDescriptor[len(withDescriptor)-6:]))
	truncatedDeflate := append(bytes.Clone(withDescriptor[:central-17]), withDescriptor[central-16:]...)
	central--
	compressedSize := binary.LittleEndian.Uint32(truncatedDeflate[central+20:]) - 1
	binary.LittleEndian.PutUint32(truncatedDeflate[central+20:], compressedSize)
	binary.LittleEndian.PutUint32(truncatedDeflate[central-8:], compressedSize)
	binary.LittleEndian.PutUint32(truncatedDeflate[len(truncatedDeflate)-6:], uint32(central))
	for _, test := range []struct {
		name string
		base []byte
		edit func([]byte, int, int)
	}{
		{"zero CRC", withoutDescriptor, func(data []byte, central, descriptor int) {
			binary.LittleEndian.PutUint32(data[14:], 0)
			binary.LittleEndian.PutUint32(data[central+16:], 0)
		}},
		{"local CRC", withoutDescriptor, func(data []byte, central, descriptor int) { data[14] ^= 1 }},
		{"local compressed size", withoutDescriptor, func(data []byte, central, descriptor int) { data[18] ^= 1 }},
		{"local uncompressed size", withoutDescriptor, func(data []byte, central, descriptor int) { data[22] ^= 1 }},
		{"central start disk", withDescriptor, func(data []byte, central, descriptor int) { binary.LittleEndian.PutUint16(data[central+34:], 1) }},
		{"central ZIP64 start disk", withDescriptor, func(data []byte, central, descriptor int) { binary.LittleEndian.PutUint16(data[central+34:], 0xffff) }},
		{"deflate trailing byte signed descriptor", trailingDeflate(withDescriptor, 16, []byte{0x42}), func([]byte, int, int) {}},
		{"deflate trailing bytes unsigned descriptor", trailingDeflate(unsigned, 12, bytes.Repeat([]byte{0x42}, 8192)), func([]byte, int, int) {}},
		{"deflate trailing byte no descriptor", trailingDeflate(deflateWithoutDescriptor, 0, []byte{0x42}), func([]byte, int, int) {}},
		{"deflate truncated stream", truncatedDeflate, func([]byte, int, int) {}},
		{"store trailing byte no descriptor", trailingDeflate(withoutDescriptor, 0, []byte{0x42}), func([]byte, int, int) {}},
		{"deflate incorrect uncompressed size", withDescriptor, func(data []byte, central, descriptor int) {
			size := binary.LittleEndian.Uint32(data[central+24:]) + 1
			binary.LittleEndian.PutUint32(data[central+24:], size)
			binary.LittleEndian.PutUint32(data[descriptor+12:], size)
		}},
		{"store incorrect uncompressed size", withoutDescriptor, func(data []byte, central, descriptor int) {
			size := binary.LittleEndian.Uint32(data[central+24:]) + 1
			binary.LittleEndian.PutUint32(data[central+24:], size)
			binary.LittleEndian.PutUint32(data[22:], size)
		}},
		{"descriptor local CRC", withDescriptor, func(data []byte, central, descriptor int) { data[14] = 1 }},
		{"descriptor local compressed size", withDescriptor, func(data []byte, central, descriptor int) { data[18] = 1 }},
		{"descriptor local uncompressed size", withDescriptor, func(data []byte, central, descriptor int) { data[22] = 1 }},
		{"descriptor CRC", withDescriptor, func(data []byte, central, descriptor int) { data[descriptor+4] ^= 1 }},
		{"descriptor compressed size", withDescriptor, func(data []byte, central, descriptor int) { data[descriptor+8] ^= 1 }},
		{"descriptor uncompressed size", withDescriptor, func(data []byte, central, descriptor int) { data[descriptor+12] ^= 1 }},
		{"descriptor signature", withDescriptor, func(data []byte, central, descriptor int) { data[descriptor] ^= 1 }},
		{"descriptor too long", withDescriptor, func(data []byte, central, descriptor int) {
			value := binary.LittleEndian.Uint32(data[central+20:])
			binary.LittleEndian.PutUint32(data[central+20:], value-1)
		}},
		{"descriptor truncated", withDescriptor, func(data []byte, central, descriptor int) {
			value := binary.LittleEndian.Uint32(data[central+20:])
			binary.LittleEndian.PutUint32(data[central+20:], value+1)
		}},
		{"unsigned descriptor CRC", unsigned, func(data []byte, central, descriptor int) { data[central-12] ^= 1 }},
		{"unsigned descriptor compressed size", unsigned, func(data []byte, central, descriptor int) { data[central-8] ^= 1 }},
		{"unsigned descriptor uncompressed size", unsigned, func(data []byte, central, descriptor int) { data[central-4] ^= 1 }},
		{"descriptor zero CRC", withDescriptor, func(data []byte, central, descriptor int) {
			binary.LittleEndian.PutUint32(data[central+16:], 0)
			binary.LittleEndian.PutUint32(data[descriptor+4:], 0)
		}},
		{"ZIP64 compressed size", withDescriptor, func(data []byte, central, descriptor int) {
			binary.LittleEndian.PutUint32(data[central+20:], 0xffffffff)
		}},
		{"ZIP64 uncompressed size", withDescriptor, func(data []byte, central, descriptor int) {
			binary.LittleEndian.PutUint32(data[central+24:], 0xffffffff)
		}},
		{"directory offset overflow", withDescriptor, func(data []byte, central, descriptor int) {
			binary.LittleEndian.PutUint32(data[len(data)-6:], 0xffffffff)
		}},
		{"entry size overflow", withDescriptor, func(data []byte, central, descriptor int) {
			binary.LittleEndian.PutUint32(data[central+20:], 0xfffffffe)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := openStore(t)
			if err := store.WithinTx(ctx, func(repo domain.Repository) error {
				for _, user := range []domain.UserID{"target", "bob"} {
					activity, err := repo.CreateActivity(ctx, user, domain.Activity{ActivityName: string(user)})
					if err != nil {
						return err
					}
					if _, err := repo.CreateBooking(ctx, user, domain.Booking{Day: "2026-12-29", Start: 20, ActivityID: activity.ID, Comment: string(user)}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			targetActivities, targetBookings := snapshot(t, store, "target")
			bobActivities, bobBookings := snapshot(t, store, "bob")
			data := bytes.Clone(test.base)
			central := int(binary.LittleEndian.Uint32(data[len(data)-6:]))
			descriptor := central - 16
			test.edit(data, central, descriptor)
			if test.name == "zero CRC" {
				reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
				if err != nil {
					t.Fatal(err)
				}
				stream, err := reader.File[0].Open()
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(stream)
				if err != nil || !bytes.Equal(got, content) || crc32.ChecksumIEEE(got) == 0 {
					t.Fatalf("fixture does not demonstrate archive/zip CRC zero gap: %v", err)
				}
				if err := stream.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := backup.New(transactionFailureStore{}).Restore(ctx, "target", data); !errors.Is(err, domain.ErrValidation) {
				t.Errorf("expected validation before transaction, got %v", err)
			}
			if err := backup.New(store).Restore(ctx, "target", data); !errors.Is(err, domain.ErrValidation) {
				t.Errorf("expected validation error, got %v", err)
			}
			gotTargetActivities, gotTargetBookings := snapshot(t, store, "target")
			gotBobActivities, gotBobBookings := snapshot(t, store, "bob")
			if !reflect.DeepEqual(gotTargetActivities, targetActivities) || !reflect.DeepEqual(gotTargetBookings, targetBookings) || !reflect.DeepEqual(gotBobActivities, bobActivities) || !reflect.DeepEqual(gotBobBookings, bobBookings) {
				t.Error("invalid archive changed user data")
			}
		})
	}
}

type failingStore struct {
	domain.Store
	err error
}

type cancelAfterDeleteStore struct {
	domain.Store
	cancel context.CancelFunc
}

func (store cancelAfterDeleteStore) WithinTx(ctx context.Context, fn func(domain.Repository) error) error {
	return store.Store.WithinTx(ctx, func(repo domain.Repository) error {
		return fn(cancelAfterDeleteRepository{Repository: repo, cancel: store.cancel})
	})
}

type cancelAfterDeleteRepository struct {
	domain.Repository
	cancel context.CancelFunc
}

func (repo cancelAfterDeleteRepository) DeleteUserData(ctx context.Context, user domain.UserID) error {
	if err := repo.Repository.DeleteUserData(ctx, user); err != nil {
		return err
	}
	repo.cancel()
	return nil
}

func TestRestoreCancellationAfterDeleteRollsBack(t *testing.T) {
	store := openStore(t)
	if err := store.WithinTx(context.Background(), func(repo domain.Repository) error {
		activity, err := repo.CreateActivity(context.Background(), "alice", domain.Activity{ActivityName: "original"})
		if err != nil {
			return err
		}
		_, err = repo.CreateBooking(context.Background(), "alice", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID, Comment: "original"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	beforeActivities, beforeBookings := snapshot(t, store, "alice")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data := zipEntries(t, map[string]string{"backup.json": `{"version":1,"activities":[],"bookings":[]}`})
	if err := backup.New(cancelAfterDeleteStore{Store: store, cancel: cancel}).Restore(ctx, "alice", data); !errors.Is(err, context.Canceled) {
		t.Fatalf("restore returned %v, want context cancellation", err)
	}
	afterActivities, afterBookings := snapshot(t, store, "alice")
	if !reflect.DeepEqual(afterActivities, beforeActivities) || !reflect.DeepEqual(afterBookings, beforeBookings) {
		t.Fatal("canceled restore changed existing data")
	}
}

func (store failingStore) WithinTx(ctx context.Context, fn func(domain.Repository) error) error {
	return store.Store.WithinTx(ctx, func(repo domain.Repository) error {
		return fn(failingRepository{Repository: repo, err: store.err})
	})
}

type failingRepository struct {
	domain.Repository
	err error
}

type failingExportStore struct {
	domain.Store
	err error
}

func (store failingExportStore) WithinTx(ctx context.Context, fn func(domain.Repository) error) error {
	return store.Store.WithinTx(ctx, func(repo domain.Repository) error {
		return fn(failingExportRepository{Repository: repo, err: store.err})
	})
}

type failingExportRepository struct {
	domain.Repository
	err error
}

func (repo failingExportRepository) WalkActivities(context.Context, domain.UserID, int, func(domain.Activity) error) error {
	return repo.err
}

func TestRestoreRollsBackWhenStoredDataCannotBeExported(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		_, err := repo.CreateActivity(ctx, "alice", domain.Activity{ActivityName: "original"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := snapshot(t, store, "alice")
	injected := errors.New("export verification failed")
	data := zipEntries(t, map[string]string{"backup.json": `{"version":1,"activities":[],"bookings":[]}`})
	if err := backup.New(failingExportStore{Store: store, err: injected}).Restore(ctx, "alice", data); !errors.Is(err, injected) {
		t.Fatalf("expected export verification error, got %v", err)
	}
	after, _ := snapshot(t, store, "alice")
	if !reflect.DeepEqual(before, after) {
		t.Fatal("failed export verification changed existing data")
	}
}

func (repo failingRepository) CreateBooking(context.Context, domain.UserID, domain.Booking) (domain.Booking, error) {
	return domain.Booking{}, repo.err
}

func TestRestoreFailureIsAtomic(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		for _, user := range []domain.UserID{"alice", "bob"} {
			activity, err := repo.CreateActivity(ctx, user, domain.Activity{ActivityName: string(user), Hidden: true})
			if err != nil {
				return err
			}
			if _, err := repo.CreateBooking(ctx, user, domain.Booking{Day: "2026-12-29", Start: 20, ActivityID: activity.ID, Comment: string(user)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	aliceActivities, aliceBookings := snapshot(t, store, "alice")
	bobActivities, bobBookings := snapshot(t, store, "bob")
	valid := `{"version":1,"activities":[{"id":1,"projectName":"p","activityName":"a","projectId":"p","activityId":"a","hidden":false}],"bookings":[{"id":2,"bookingday":"2026-12-29","starttime":"23:00","endtime":"24:00","activity":1,"comment":"x"}]}`
	archive := func(content string) []byte { return zipEntries(t, map[string]string{"backup.json": content}) }
	cases := map[string][]byte{
		"corrupt ZIP":              []byte("not a zip"),
		"wrong path":               zipEntries(t, map[string]string{"../backup.json": valid}),
		"extra entry":              zipEntries(t, map[string]string{"backup.json": valid, "extra": "x"}),
		"version":                  archive(strings.Replace(valid, `"version":1`, `"version":2`, 1)),
		"malformed JSON":           archive(valid[:len(valid)-1]),
		"trailing JSON":            archive(valid + `{}`),
		"duplicate key":            archive(strings.Replace(valid, `"version":1`, `"version":1,"version":1`, 1)),
		"missing activities":       archive(`{"version":1,"bookings":[]}`),
		"null activities":          archive(`{"version":1,"activities":null,"bookings":[]}`),
		"missing field":            archive(strings.Replace(valid, `"hidden":false`, `"other":false`, 1)),
		"null field":               archive(strings.Replace(valid, `"hidden":false`, `"hidden":null`, 1)),
		"duplicate activity":       archive(strings.Replace(valid, `}],"bookings"`, `},{"id":1,"projectName":"x","activityName":"x","projectId":"x","activityId":"x","hidden":false}],"bookings"`, 1)),
		"duplicate booking":        archive(strings.Replace(valid, `}]}`, `},{"id":2,"bookingday":"2026-12-29","starttime":"12:00","activity":1,"comment":""}]}`, 1)),
		"foreign reference":        archive(strings.Replace(valid, `"activity":1`, fmt.Sprintf(`"activity":%d`, bobActivities[0].ID), 1)),
		"absent reference":         archive(strings.Replace(valid, `"activity":1`, `"activity":999`, 1)),
		"missing reference":        archive(strings.Replace(valid, `"activity":1,`, ``, 1)),
		"invalid date":             archive(strings.Replace(valid, "2026-12-29", "2026-02-30", 1)),
		"invalid start":            archive(strings.Replace(valid, `"starttime":"23:00"`, `"starttime":"24:00"`, 1)),
		"invalid end":              archive(strings.Replace(valid, `"endtime":"24:00"`, `"endtime":"24:01"`, 1)),
		"null end":                 archive(strings.Replace(valid, `"endtime":"24:00"`, `"endtime":null`, 1)),
		"wrong case":               archive(strings.Replace(valid, `"version"`, `"Version"`, 1)),
		"unicode folded key":       archive(strings.Replace(valid, `"starttime":`, `"starttime":"23:00","\u017ftarttime":`, 1)),
		"unicode folded key alone": archive(strings.Replace(valid, `"starttime":`, `"\u017ftarttime":`, 1)),
		"escaped duplicate key":    archive(strings.Replace(valid, `"version":1`, `"version":1,"\u0076ersion":1`, 1)),
		"wrong nested case":        archive(strings.Replace(valid, `"activityName":`, `"ActivityName":`, 1)),
		"isolated high surrogate":  archive(strings.Replace(valid, `"comment":"x"`, `"comment":"\ud800"`, 1)),
		"isolated low surrogate":   archive(strings.Replace(valid, `"comment":"x"`, `"comment":"\udc00"`, 1)),
		"bad surrogate pair":       archive(strings.Replace(valid, `"comment":"x"`, `"comment":"\ud800\u0041"`, 1)),
		"surrogate in key":         archive(strings.Replace(valid, `"comment":`, `"\ud800":`, 1)),
		"oversized input":          make([]byte, 16*1024*1024+1),
		"oversized expanded":       archive(`{"version":1,"activities":[],"bookings":[],"padding":"` + strings.Repeat("a", 32*1024*1024) + `"}`),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			err := backup.New(store).Restore(ctx, "alice", data)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("expected validation error, got %v", err)
			}
			gotActivities, gotBookings := snapshot(t, store, "alice")
			if !reflect.DeepEqual(gotActivities, aliceActivities) || !reflect.DeepEqual(gotBookings, aliceBookings) {
				t.Fatalf("restore changed original data: %+v %+v", gotActivities, gotBookings)
			}
		})
	}
	injected := errors.New("injected database error")
	err := backup.New(failingStore{Store: store, err: injected}).Restore(ctx, "alice", archive(valid))
	if !errors.Is(err, injected) {
		t.Fatalf("expected injected error, got %v", err)
	}
	gotActivities, gotBookings := snapshot(t, store, "alice")
	if !reflect.DeepEqual(gotActivities, aliceActivities) || !reflect.DeepEqual(gotBookings, aliceBookings) {
		t.Fatalf("database failure changed original data: %+v %+v", gotActivities, gotBookings)
	}
	gotActivities, gotBookings = snapshot(t, store, "bob")
	if !reflect.DeepEqual(gotActivities, bobActivities) || !reflect.DeepEqual(gotBookings, bobBookings) {
		t.Fatalf("other user changed: %+v %+v", gotActivities, gotBookings)
	}
}

func TestExportArchiveContract(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		activity, err := repo.CreateActivity(ctx, "alice", domain.Activity{ProjectName: "Project", ActivityName: "Work", ProjectID: "P", ActivityID: "A", Hidden: true})
		if err != nil {
			return err
		}
		end := domain.MinuteOfDay(1440)
		if _, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 1430, End: &end, ActivityID: activity.ID, Comment: "done"}); err != nil {
			return err
		}
		_, err = repo.CreateActivity(ctx, "bob", domain.Activity{ActivityName: "secret"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	data, err := backup.New(store).Export(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(reader.File) != 1 || reader.File[0].Name != "backup.json" {
		t.Fatalf("ZIP structure: %v", err)
	}
	entry, err := reader.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	var got any
	if err := json.Unmarshal(content, &got); err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal([]byte(`{"version":1,"activities":[{"id":1,"projectName":"Project","activityName":"Work","projectId":"P","activityId":"A","hidden":true}],"bookings":[{"id":1,"bookingday":"2026-12-29","starttime":"23:50","endtime":"24:00","activity":1,"comment":"done"}]}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected archive contents: %s", content)
	}
}

type transactionFailureStore struct{ domain.Store }

func (store transactionFailureStore) WithinTx(context.Context, func(domain.Repository) error) error {
	return errors.New("validation must finish before transaction")
}

func TestRestoreRejectsTooManyRecordsBeforeTransaction(t *testing.T) {
	var content strings.Builder
	content.WriteString(`{"version":1,"activities":[`)
	for index := 0; index < 100001; index++ {
		if index > 0 {
			content.WriteByte(',')
		}
		fmt.Fprintf(&content, `{"id":%d,"projectName":"","activityName":"","projectId":"","activityId":"","hidden":false}`, index)
	}
	content.WriteString(`],"bookings":[]}`)
	data := zipEntries(t, map[string]string{"backup.json": content.String()})
	err := backup.New(transactionFailureStore{}).Restore(context.Background(), "alice", data)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected validation error, got %v", err)
	}
}

func TestRestoreRejectsDamagedZIPContents(t *testing.T) {
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, err := writer.CreateHeader(&zip.FileHeader{Name: "backup.json", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	content := []byte(`{"version":1,"activities":[],"bookings":[]}`)
	if _, err := entry.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data := buffer.Bytes()
	index := bytes.Index(data, content)
	if index < 0 {
		t.Fatal("stored content not found")
	}
	data[index+1] ^= 1
	store := openStore(t)
	if err := backup.New(store).Restore(context.Background(), "alice", data); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected validation error, got %v", err)
	}
}

func TestRestoreEmptyAndUnconfirmedTimeOrder(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := backup.New(store)
	content := `{"version":1,"activities":[{"id":91,"projectName":"","activityName":"a","projectId":"","activityId":"","hidden":false}],"bookings":[{"id":72,"bookingday":"2026-12-29","starttime":"12:00","endtime":"12:00","activity":91,"comment":""},{"id":73,"bookingday":"2026-12-29","starttime":"13:00","endtime":"12:00","activity":91,"comment":""}]}`
	if err := service.Restore(ctx, "alice", zipEntries(t, map[string]string{"backup.json": content})); err != nil {
		t.Fatal(err)
	}
	activities, bookings := snapshot(t, store, "alice")
	if len(activities) != 1 || len(bookings) != 2 || bookings[0].End == nil || *bookings[0].End != 720 || bookings[1].End == nil || *bookings[1].End != 720 {
		t.Fatalf("unexpected restored data: %+v %+v", activities, bookings)
	}
	empty := zipEntries(t, map[string]string{"backup.json": `{"version":1,"activities":[],"bookings":[]}`})
	if err := service.Restore(ctx, "alice", empty); err != nil {
		t.Fatal(err)
	}
	activities, bookings = snapshot(t, store, "alice")
	if len(activities) != 0 || len(bookings) != 0 {
		t.Fatalf("empty restore retained data: %+v %+v", activities, bookings)
	}
	data, err := service.Export(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Restore(ctx, "alice", data); err != nil {
		t.Fatalf("empty export cannot be restored: %v", err)
	}
}

type noListsStore struct{ domain.Store }

func (store noListsStore) Read(ctx context.Context, fn func(domain.Repository) error) error {
	return store.Store.Read(ctx, func(repo domain.Repository) error {
		return fn(noListsRepository{Repository: repo})
	})
}

func (store noListsStore) WithinTx(ctx context.Context, fn func(domain.Repository) error) error {
	return store.Store.WithinTx(ctx, func(repo domain.Repository) error {
		return fn(noListsRepository{Repository: repo})
	})
}

type noListsRepository struct{ domain.Repository }

func (repo noListsRepository) ListActivities(context.Context, domain.UserID, bool) ([]domain.Activity, error) {
	return nil, errors.New("export materialized activity list")
}

func (repo noListsRepository) ListAllBookings(context.Context, domain.UserID) ([]domain.Booking, error) {
	return nil, errors.New("export materialized booking list")
}

func TestExportWalksRepositoryRecords(t *testing.T) {
	store := openStore(t)
	if _, err := backup.New(noListsStore{store}).Export(context.Background(), "alice"); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreDoesNotListExistingRecords(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		activity, err := repo.CreateActivity(ctx, "alice", domain.Activity{ActivityName: "old"})
		if err != nil {
			return err
		}
		_, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	data := zipEntries(t, map[string]string{"backup.json": `{"version":1,"activities":[],"bookings":[]}`})
	if err := backup.New(noListsStore{store}).Restore(ctx, "alice", data); err != nil {
		t.Fatal(err)
	}
	activities, bookings := snapshot(t, store, "alice")
	if len(activities) != 0 || len(bookings) != 0 {
		t.Fatal("existing records were not removed")
	}
}

func TestRestoreAcceptsLargeHTMLCharactersAsExportable(t *testing.T) {
	content := `{"version":1,"activities":[{"id":1,"projectName":"` + strings.Repeat("<", 6*1024*1024) + `","activityName":"","projectId":"","activityId":"","hidden":false}],"bookings":[]}`
	data := zipEntries(t, map[string]string{"backup.json": content})
	if err := backup.New(transactionFailureStore{}).Restore(context.Background(), "alice", data); err == nil || err.Error() != "validation must finish before transaction" {
		t.Fatalf("expected validation to reach transaction, got %v", err)
	}
}

func TestExportRejectsInvalidUTF8(t *testing.T) {
	ctx := context.Background()
	for _, target := range []string{"activity", "booking"} {
		t.Run(target, func(t *testing.T) {
			store := openStore(t)
			if err := store.WithinTx(ctx, func(repo domain.Repository) error {
				activity := domain.Activity{}
				if target == "activity" {
					activity.ProjectName = string([]byte{0xff})
				}
				created, err := repo.CreateActivity(ctx, "alice", activity)
				if err != nil || target == "activity" {
					return err
				}
				_, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", ActivityID: created.ID, Comment: string([]byte{0xff})})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			data, err := backup.New(store).Export(ctx, "alice")
			if !errors.Is(err, domain.ErrValidation) || data != nil {
				t.Fatalf("expected validation error, got archive length %d and error %v", len(data), err)
			}
		})
	}
}

func TestExportRejectsStoredFieldOverJSONLimit(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		_, err := repo.CreateActivity(ctx, "alice", domain.Activity{ProjectName: strings.Repeat("\u00e4", 16*1024*1024+1)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	data, err := backup.New(store).Export(ctx, "alice")
	if !errors.Is(err, domain.ErrValidation) || data != nil {
		t.Fatalf("expected validation error, got archive length %d and error %v", len(data), err)
	}
}

func TestRoundTripStoredFieldsLargerThanOneMiB(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	field := strings.Repeat("x", 1024*1024+1)
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		activity, err := repo.CreateActivity(ctx, "alice", domain.Activity{ProjectName: field})
		if err != nil {
			return err
		}
		_, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID, Comment: field})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	service := backup.New(store)
	data, err := service.Export(ctx, "alice")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if err := service.Restore(ctx, "alice", data); err != nil {
		t.Fatalf("restore: %v", err)
	}
	activities, bookings := snapshot(t, store, "alice")
	if len(activities) != 1 || len(bookings) != 1 || activities[0].ProjectName != field || bookings[0].Comment != field {
		t.Fatal("large fields changed during roundtrip")
	}
}

func TestRestoreLargeFieldsCanBeExportedAgain(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	field := strings.Repeat("\u00e4", 512*1024+1)
	content := `{"version":1,"activities":[{"id":1,"projectName":"` + field + `","activityName":"` + field + `","projectId":"` + field + `","activityId":"` + field + `","hidden":true}],"bookings":[{"id":1,"bookingday":"2026-12-29","starttime":"00:00","activity":1,"comment":"` + field + `"}]}`
	service := backup.New(store)
	if err := service.Restore(ctx, "alice", zipEntries(t, map[string]string{"backup.json": content})); err != nil {
		t.Fatalf("restore: %v", err)
	}
	data, err := service.Export(ctx, "alice")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if err := service.Restore(ctx, "bob", data); err != nil {
		t.Fatalf("second restore: %v", err)
	}
	activities, bookings := snapshot(t, store, "bob")
	if len(activities) != 1 || len(bookings) != 1 || activities[0].ProjectName != field || activities[0].ActivityName != field || activities[0].ProjectID != field || activities[0].ActivityID != field || bookings[0].Comment != field || bookings[0].ActivityID != activities[0].ID {
		t.Fatal("imported large fields changed during roundtrip")
	}
}

func TestExportStoredMultibyteFields(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	var activity domain.Activity
	if err := store.WithinTx(ctx, func(repo domain.Repository) (err error) {
		activity, err = repo.CreateActivity(ctx, "alice", domain.Activity{ProjectName: strings.Repeat("\u00e4", 512*1024)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.New(store).Export(ctx, "alice"); err != nil {
		t.Fatalf("field at byte limit: %v", err)
	}
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		_, err := repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID, Comment: strings.Repeat("\u00e4", 512*1024+1)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.New(store).Export(ctx, "alice"); err != nil {
		t.Fatalf("UTF-8 booking comment larger than 1 MiB: %v", err)
	}
}

func TestRestoreRejectsManyZIPEntriesBeforeAllocation(t *testing.T) {
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for index := 0; index < 10000; index++ {
		if _, err := writer.Create(fmt.Sprintf("entry-%d", index)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data := buffer.Bytes()
	forged := bytes.Clone(data)
	binary.LittleEndian.PutUint16(forged[len(forged)-14:], 1)
	binary.LittleEndian.PutUint16(forged[len(forged)-12:], 1)
	for name, archive := range map[string][]byte{"honest": data, "forged count": forged} {
		t.Run(name, func(t *testing.T) {
			allocations := testing.AllocsPerRun(1, func() {
				if err := backup.New(transactionFailureStore{}).Restore(context.Background(), "alice", archive); !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("expected validation error, got %v", err)
				}
			})
			if allocations > 1000 {
				t.Fatalf("ZIP rejection allocated %.0f objects", allocations)
			}
		})
	}
}

func TestRestoreAcceptsOpenBookingAndValidSurrogates(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	content := `{"version":1,"activities":[{"id":1,"projectName":"\ud83d\ude00","activityName":"\\ud800","projectId":"","activityId":"","hidden":false}],"bookings":[{"id":2,"bookingday":"2026-12-29","starttime":"12:00","activity":1,"comment":""}]}`
	if err := backup.New(store).Restore(ctx, "alice", zipEntries(t, map[string]string{"backup.json": content})); err != nil {
		t.Fatal(err)
	}
	activities, bookings := snapshot(t, store, "alice")
	if len(activities) != 1 || activities[0].ProjectName != "\U0001f600" || activities[0].ActivityName != `\ud800` || len(bookings) != 1 || bookings[0].End != nil {
		t.Fatalf("unexpected restored data: %+v %+v", activities, bookings)
	}
}

type generatedStore struct {
	domain.Store
	repo *generatedRepository
}

func (store generatedStore) Read(ctx context.Context, fn func(domain.Repository) error) error {
	return fn(store.repo)
}

type generatedRepository struct {
	domain.Repository
	field     string
	count     int
	visited   int
	bookings  bool
	duplicate bool
}

func (repo *generatedRepository) WalkActivities(ctx context.Context, user domain.UserID, maxFieldBytes int, visit func(domain.Activity) error) error {
	if repo.bookings {
		return visit(domain.Activity{ID: 0})
	}
	for index := 0; index < repo.count; index++ {
		repo.visited++
		activity := domain.Activity{ID: int64(index), ProjectName: repo.field}
		if repo.duplicate {
			activity.ActivityName, activity.ProjectID, activity.ActivityID = repo.field, repo.field, repo.field
		}
		if err := visit(activity); err != nil {
			return err
		}
	}
	return nil
}

func (repo *generatedRepository) WalkBookings(ctx context.Context, user domain.UserID, maxFieldBytes int, visit func(domain.Booking) error) error {
	if !repo.bookings {
		return nil
	}
	for index := 0; index < repo.count; index++ {
		repo.visited++
		if err := visit(domain.Booking{ID: int64(index), Day: "2026-12-29", Comment: repo.field}); err != nil {
			return err
		}
	}
	return nil
}

func TestExportStopsAtRecordAndJSONLimits(t *testing.T) {
	for _, test := range []struct {
		name        string
		field       string
		count       int
		wantVisited int
		bookings    bool
		wantReason  string
	}{
		{name: "activity records", count: 100010, wantVisited: 100001, wantReason: "record limit exceeded"},
		{name: "booking records", count: 100010, wantVisited: 100001, bookings: true, wantReason: "record limit exceeded"},
		{name: "escaped activity JSON", field: strings.Repeat("\x01", 1024*1024), count: 10, wantVisited: 6, wantReason: "uncompressed size limit exceeded"},
		{name: "escaped booking JSON", field: strings.Repeat("\x01", 1024*1024), count: 10, wantVisited: 6, bookings: true, wantReason: "uncompressed size limit exceeded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := &generatedRepository{field: test.field, count: test.count, bookings: test.bookings}
			archive, err := backup.New(generatedStore{repo: repo}).Export(context.Background(), "alice")
			if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), test.wantReason) || archive != nil || repo.visited != test.wantVisited {
				t.Fatalf("archive length %d, error %v, visited %d", len(archive), err, repo.visited)
			}
		})
	}
}

func TestExportStopsAtCompressedSizeLimit(t *testing.T) {
	data := make([]byte, 768*1024)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	repo := &generatedRepository{field: base64.StdEncoding.EncodeToString(data), count: 25}
	archive, err := backup.New(generatedStore{repo: repo}).Export(context.Background(), "alice")
	if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "archive size limit exceeded") || archive != nil || repo.visited != repo.count {
		t.Fatalf("archive length %d, error %v, visited %d", len(archive), err, repo.visited)
	}
}

func TestExportLargeHTMLCharactersWithinJSONLimit(t *testing.T) {
	field := strings.Repeat("<&>", 2*1024*1024)
	repo := &generatedRepository{field: field, count: 1}
	data, err := backup.New(generatedStore{repo: repo}).Export(context.Background(), "alice")
	if err != nil {
		t.Fatalf("export of JSON within limit: %v", err)
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := reader.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	var document struct {
		Activities []struct {
			ProjectName string `json:"projectName"`
		} `json:"activities"`
	}
	if err := json.Unmarshal(content, &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Activities) != 1 || document.Activities[0].ProjectName != field {
		t.Fatal("export changed the field")
	}
}

func TestRestoreRejectsZIPPrefixWithAdjustedOffsets(t *testing.T) {
	data := zipEntries(t, map[string]string{"backup.json": `{"version":1,"activities":[],"bookings":[]}`})
	prefix := []byte("prefix")
	data = append(prefix, data...)
	end := len(data) - 22
	directory := int(binary.LittleEndian.Uint32(data[end+16:])) + len(prefix)
	binary.LittleEndian.PutUint32(data[end+16:], uint32(directory))
	localHeader := binary.LittleEndian.Uint32(data[directory+42:])
	binary.LittleEndian.PutUint32(data[directory+42:], localHeader+uint32(len(prefix)))
	if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("fixture is not a valid ZIP: %v", err)
	}
	if err := backup.New(transactionFailureStore{}).Restore(context.Background(), "alice", data); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected prefix validation error, got %v", err)
	}
}

func TestExportJSONSizeBoundary(t *testing.T) {
	const limit = 32 * 1024 * 1024
	const emptyDocument = `{"version":1,"activities":[{"id":0,"projectName":"","activityName":"","projectId":"","activityId":"","hidden":false}],"bookings":[]}`
	for _, test := range []struct {
		name    string
		field   string
		wantErr bool
	}{
		{name: "exact limit", field: strings.Repeat("x", limit-len(emptyDocument))},
		{name: "one byte over", field: strings.Repeat("x", limit-len(emptyDocument)+1), wantErr: true},
		{name: "escaped newline at limit", field: strings.Repeat("\n", (limit-len(emptyDocument))/2) + strings.Repeat("x", (limit-len(emptyDocument))%2)},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := &generatedRepository{field: test.field, count: 1}
			data, err := backup.New(generatedStore{repo: repo}).Export(context.Background(), "alice")
			if test.wantErr {
				if !errors.Is(err, domain.ErrValidation) || data != nil {
					t.Fatalf("expected size error, got length %d and %v", len(data), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil || len(reader.File) != 1 || reader.File[0].UncompressedSize64 != limit {
				t.Fatalf("expected exactly %d uncompressed bytes, reader=%v err=%v", limit, reader, err)
			}
		})
	}
}

func TestExportDuplicateLargeFieldsHasBoundedAllocation(t *testing.T) {
	field := strings.Repeat("<&>", 3*1024*1024)
	repo := &generatedRepository{field: field, count: 1, duplicate: true}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	data, err := backup.New(generatedStore{repo: repo}).Export(context.Background(), "alice")
	runtime.ReadMemStats(&after)
	if !errors.Is(err, domain.ErrValidation) || data != nil {
		t.Fatalf("expected size error, got length %d and %v", len(data), err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 24*1024*1024 {
		t.Fatalf("export allocated %d bytes for duplicated fields", allocated)
	}
}

func TestExportJSONEscapingRoundTrip(t *testing.T) {
	var controls strings.Builder
	for character := byte(0); character < 0x20; character++ {
		controls.WriteByte(character)
	}
	field := strings.Repeat("x", 32762) + "\u00e4\u2028\u2029\"\\<&>" + controls.String()
	for _, bookings := range []bool{false, true} {
		repo := &generatedRepository{field: field, count: 1, bookings: bookings}
		data, err := backup.New(generatedStore{repo: repo}).Export(context.Background(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		entry, err := reader.File[0].Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(entry)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(content, []byte(`\u2028\u2029`)) || !bytes.Contains(content, []byte{60, 38, 62}) {
			t.Fatalf("unexpected JSON escaping: %q", content[len(content)-200:])
		}
		var document struct {
			Activities []struct {
				ProjectName string `json:"projectName"`
			} `json:"activities"`
			Bookings []struct {
				Comment string `json:"comment"`
			} `json:"bookings"`
		}
		if err := json.NewDecoder(bytes.NewReader(content)).Decode(&document); err != nil {
			t.Fatal(err)
		}
		if err := entry.Close(); err != nil {
			t.Fatal(err)
		}
		if bookings {
			if len(document.Bookings) != 1 || document.Bookings[0].Comment != field {
				t.Fatal("booking field changed")
			}
		} else if len(document.Activities) != 1 || document.Activities[0].ProjectName != field {
			t.Fatal("activity field changed")
		}
	}
}
