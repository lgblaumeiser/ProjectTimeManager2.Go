package backup

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"strconv"
	"unicode/utf8"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

const (
	maxArchiveSize = 16 * 1024 * 1024
	maxJSONSize    = 32 * 1024 * 1024
	maxJSONDepth   = 64
	maxRecords     = 100000
	maxFieldSize   = maxJSONSize
)

type archiveDocument struct {
	Version    *int               `json:"version"`
	Activities *[]archiveActivity `json:"activities"`
	Bookings   *[]archiveBooking  `json:"bookings"`
}

type archiveActivity struct {
	ID           *int64  `json:"id"`
	ProjectName  *string `json:"projectName"`
	ActivityName *string `json:"activityName"`
	ProjectID    *string `json:"projectId"`
	ActivityID   *string `json:"activityId"`
	Hidden       *bool   `json:"hidden"`
}

type archiveBooking struct {
	ID       *int64  `json:"id"`
	Day      *string `json:"bookingday"`
	Start    *string `json:"starttime"`
	End      *string `json:"endtime,omitempty"`
	Activity *int64  `json:"activity"`
	Comment  *string `json:"comment"`
}

type archiveSource interface {
	WalkActivities(context.Context, domain.UserID, int, func(domain.Activity) error) error
	WalkBookings(context.Context, domain.UserID, int, func(domain.Booking) error) error
}

type archiveLimits struct {
	archiveSize int
	jsonSize    int
}

func encodeArchive(ctx context.Context, repo archiveSource, user domain.UserID, limits archiveLimits) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	version := 1
	activities := make([]archiveActivity, 0)
	bookings := make([]archiveBooking, 0)
	document := archiveDocument{Version: &version, Activities: &activities, Bookings: &bookings}
	size := len(`{"version":1,"activities":[],"bookings":[]}`)
	addSize := func(amount int) error {
		if amount > limits.jsonSize-size {
			return invalidArchive("uncompressed size limit exceeded")
		}
		size += amount
		return nil
	}
	if err := addSize(0); err != nil {
		return nil, err
	}
	count := 0
	activityIDs := make(map[int64]int64)
	err := repo.WalkActivities(ctx, user, maxFieldSize, func(activity domain.Activity) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if count > maxRecords {
			return invalidArchive("record limit exceeded")
		}
		if len(activity.ProjectName) > maxFieldSize || len(activity.ActivityName) > maxFieldSize || len(activity.ProjectID) > maxFieldSize || len(activity.ActivityID) > maxFieldSize {
			return invalidArchive("field size limit exceeded")
		}
		if !utf8.ValidString(activity.ProjectName) || !utf8.ValidString(activity.ActivityName) || !utf8.ValidString(activity.ProjectID) || !utf8.ValidString(activity.ActivityID) {
			return invalidArchive("invalid UTF-8 field")
		}
		archiveID := int64(count)
		recordSize := len(`{"id":,"projectName":,"activityName":,"projectId":,"activityId":,"hidden":}`) + len(strconv.FormatInt(archiveID, 10)) + len(strconv.FormatBool(activity.Hidden))
		recordSize += jsonStringSize(activity.ProjectName) + jsonStringSize(activity.ActivityName) + jsonStringSize(activity.ProjectID) + jsonStringSize(activity.ActivityID)
		if count > 1 {
			recordSize++
		}
		if err := addSize(recordSize); err != nil {
			return err
		}
		activityIDs[activity.ID] = archiveID
		activities = append(activities, archiveActivity{&archiveID, &activity.ProjectName, &activity.ActivityName, &activity.ProjectID, &activity.ActivityID, &activity.Hidden})
		return nil
	})
	if err != nil {
		return nil, err
	}
	count = 0
	err = repo.WalkBookings(ctx, user, maxFieldSize, func(booking domain.Booking) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if count > maxRecords {
			return invalidArchive("record limit exceeded")
		}
		if len(booking.Day) > maxFieldSize || len(booking.Comment) > maxFieldSize {
			return invalidArchive("field size limit exceeded")
		}
		if !utf8.ValidString(string(booking.Day)) || !utf8.ValidString(booking.Comment) {
			return invalidArchive("invalid UTF-8 field")
		}
		if _, err := domain.ParseDate(string(booking.Day)); err != nil || !booking.Start.ValidStart() || (booking.End != nil && !booking.End.ValidEnd()) {
			return invalidArchive("invalid booking date or time")
		}
		activityID, ok := activityIDs[booking.ActivityID]
		if !ok {
			return invalidArchive("invalid booking activity")
		}
		archiveID := int64(count)
		day, start := string(booking.Day), booking.Start.String()
		var end *string
		if booking.End != nil {
			value := booking.End.String()
			end = &value
		}
		recordSize := len(`{"id":,"bookingday":,"starttime":,"activity":,"comment":}`) + len(strconv.FormatInt(archiveID, 10)) + len(strconv.FormatInt(activityID, 10))
		recordSize += jsonStringSize(day) + jsonStringSize(start) + jsonStringSize(booking.Comment)
		if end != nil {
			recordSize += len(`,"endtime":`) + jsonStringSize(*end)
		}
		if count > 1 {
			recordSize++
		}
		if err := addSize(recordSize); err != nil {
			return err
		}
		bookings = append(bookings, archiveBooking{&archiveID, &day, &start, end, &activityID, &booking.Comment})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var content bytes.Buffer
	encoder := json.NewEncoder(&content)
	encoder.SetEscapeHTML(false)
	if err = encoder.Encode(document); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	content.Truncate(content.Len() - 1)
	if content.Len() != size {
		return nil, invalidArchive("uncompressed size limit exceeded")
	}
	var result bytes.Buffer
	writer := zip.NewWriter(&limitedWriter{writer: &result, remaining: limits.archiveSize, reason: "archive size limit exceeded"})
	entry, err := writer.Create("backup.json")
	if err != nil {
		return nil, err
	}
	for remaining := content.Bytes(); len(remaining) > 0; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		amount := min(len(remaining), 64*1024)
		if _, err = entry.Write(remaining[:amount]); err != nil {
			return nil, err
		}
		remaining = remaining[amount:]
	}
	if err = writer.Close(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result.Bytes(), nil
}

type limitedWriter struct {
	writer    io.Writer
	remaining int
	reason    string
}

func (writer *limitedWriter) Write(data []byte) (int, error) {
	if len(data) > writer.remaining {
		return 0, invalidArchive(writer.reason)
	}
	written, err := writer.writer.Write(data)
	writer.remaining -= written
	return written, err
}

func jsonStringSize(text string) int {
	size := len(text) + 2
	for _, character := range text {
		switch character {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			size++
		case '\u2028', '\u2029':
			size += 3
		default:
			if character < 0x20 {
				size += 5
			}
		}
	}
	return size
}

func decodeArchive(ctx context.Context, data []byte, limits archiveLimits) ([]domain.Activity, []domain.Booking, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if len(data) > limits.archiveSize {
		return nil, nil, invalidArchive("archive size limit exceeded")
	}
	if !singleZIPEntry(data) {
		return nil, nil, invalidArchive("invalid ZIP structure")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(reader.File) != 1 || reader.File[0].Name != "backup.json" || !reader.File[0].Mode().IsRegular() {
		return nil, nil, invalidArchive("invalid ZIP structure")
	}
	file := reader.File[0]
	if file.UncompressedSize64 > uint64(limits.jsonSize) || file.Flags&1 != 0 {
		return nil, nil, invalidArchive("invalid ZIP entry")
	}
	raw, err := file.OpenRaw()
	if err != nil {
		return nil, nil, invalidArchive("invalid ZIP entry")
	}
	compressed := &countingReader{reader: contextReader{ctx: ctx, reader: raw}}
	buffered := bufio.NewReader(compressed)
	var entry io.ReadCloser
	switch file.Method {
	case zip.Store:
		entry = io.NopCloser(buffered)
	case zip.Deflate:
		entry = flate.NewReader(buffered)
	default:
		return nil, nil, invalidArchive("invalid ZIP entry")
	}
	content, readErr := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, reader: entry}, int64(limits.jsonSize)+1))
	closeErr := entry.Close()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if readErr != nil || closeErr != nil || len(content) > limits.jsonSize || uint64(len(content)) != file.UncompressedSize64 ||
		compressed.count-uint64(buffered.Buffered()) != file.CompressedSize64 || crc32.ChecksumIEEE(content) != file.CRC32 || !utf8.Valid(content) {
		return nil, nil, invalidArchive("invalid ZIP contents")
	}
	if err := validateJSON(ctx, content); err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, invalidArchive("invalid JSON")
	}
	var document archiveDocument
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil || document.Version == nil || *document.Version != 1 || document.Activities == nil || document.Bookings == nil {
		return nil, nil, invalidArchive("invalid document")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	activities := make([]domain.Activity, 0, len(*document.Activities))
	activityIDs := make(map[int64]bool, len(*document.Activities))
	for _, item := range *document.Activities {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if item.ID == nil || item.ProjectName == nil || item.ActivityName == nil || item.ProjectID == nil || item.ActivityID == nil || item.Hidden == nil || activityIDs[*item.ID] {
			return nil, nil, invalidArchive("invalid activity")
		}
		activityIDs[*item.ID] = true
		activities = append(activities, domain.Activity{ID: *item.ID, ProjectName: *item.ProjectName, ActivityName: *item.ActivityName, ProjectID: *item.ProjectID, ActivityID: *item.ActivityID, Hidden: *item.Hidden})
	}
	bookings := make([]domain.Booking, 0, len(*document.Bookings))
	bookingIDs := make(map[int64]bool, len(*document.Bookings))
	for _, item := range *document.Bookings {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if item.ID == nil || item.Day == nil || item.Start == nil || item.Activity == nil || item.Comment == nil || bookingIDs[*item.ID] || !activityIDs[*item.Activity] {
			return nil, nil, invalidArchive("invalid booking")
		}
		day, dateErr := domain.ParseDate(*item.Day)
		start, startErr := domain.ParseTime(*item.Start, false)
		if dateErr != nil || startErr != nil {
			return nil, nil, invalidArchive("invalid booking date or time")
		}
		var end *domain.MinuteOfDay
		if item.End != nil {
			value, err := domain.ParseTime(*item.End, true)
			if err != nil {
				return nil, nil, invalidArchive("invalid booking end time")
			}
			end = &value
		}
		bookingIDs[*item.ID] = true
		bookings = append(bookings, domain.Booking{ID: *item.ID, Day: day, Start: start, End: end, ActivityID: *item.Activity, Comment: *item.Comment})
	}
	return activities, bookings, ctx.Err()
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

type countingReader struct {
	reader io.Reader
	count  uint64
}

func (reader *countingReader) Read(buffer []byte) (int, error) {
	amount, err := reader.reader.Read(buffer)
	reader.count += uint64(amount)
	return amount, err
}

func (reader contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	if len(buffer) > 64*1024 {
		buffer = buffer[:64*1024]
	}
	return reader.reader.Read(buffer)
}

func singleZIPEntry(data []byte) bool {
	for offset := len(data) - 22; offset >= 0 && offset >= len(data)-22-65535; offset-- {
		if binary.LittleEndian.Uint32(data[offset:]) != 0x06054b50 {
			continue
		}
		end := data[offset:]
		if len(end) != 22+int(binary.LittleEndian.Uint16(end[20:])) {
			continue
		}
		if binary.LittleEndian.Uint16(end[4:]) != 0 || binary.LittleEndian.Uint16(end[6:]) != 0 || binary.LittleEndian.Uint16(end[8:]) != 1 || binary.LittleEndian.Uint16(end[10:]) != 1 {
			return false
		}
		directorySize := uint64(binary.LittleEndian.Uint32(end[12:]))
		directoryOffset := uint64(binary.LittleEndian.Uint32(end[16:]))
		if directorySize < 46 || directoryOffset+directorySize != uint64(offset) {
			return false
		}
		directory := data[int(directoryOffset):offset]
		if binary.LittleEndian.Uint32(directory) != 0x02014b50 {
			return false
		}
		entrySize := 46 + int(binary.LittleEndian.Uint16(directory[28:])) + int(binary.LittleEndian.Uint16(directory[30:])) + int(binary.LittleEndian.Uint16(directory[32:]))
		if entrySize != len(directory) || binary.LittleEndian.Uint16(directory[34:]) != 0 || binary.LittleEndian.Uint32(directory[42:]) != 0 || directoryOffset < 30 || binary.LittleEndian.Uint32(data) != 0x04034b50 {
			return false
		}
		nameSize := int(binary.LittleEndian.Uint16(data[26:]))
		extraSize := int(binary.LittleEndian.Uint16(data[28:]))
		contentOffset := uint64(30 + nameSize + extraSize)
		compressedSize := binary.LittleEndian.Uint32(directory[20:])
		uncompressedSize := binary.LittleEndian.Uint32(directory[24:])
		crc := binary.LittleEndian.Uint32(directory[16:])
		if compressedSize == 0xffffffff || uncompressedSize == 0xffffffff || contentOffset > directoryOffset || uint64(compressedSize) > directoryOffset-contentOffset {
			return false
		}
		flags := binary.LittleEndian.Uint16(data[6:])
		if flags != binary.LittleEndian.Uint16(directory[8:]) ||
			binary.LittleEndian.Uint16(data[8:]) != binary.LittleEndian.Uint16(directory[10:]) ||
			!bytes.Equal(data[30:30+nameSize], directory[46:46+int(binary.LittleEndian.Uint16(directory[28:]))]) ||
			!validZIPExtra(data[30+nameSize:int(contentOffset)]) ||
			!validZIPExtra(directory[46+int(binary.LittleEndian.Uint16(directory[28:])):46+int(binary.LittleEndian.Uint16(directory[28:]))+int(binary.LittleEndian.Uint16(directory[30:]))]) {
			return false
		}
		localCRC := binary.LittleEndian.Uint32(data[14:])
		localCompressed := binary.LittleEndian.Uint32(data[18:])
		localUncompressed := binary.LittleEndian.Uint32(data[22:])
		endOfContent := contentOffset + uint64(compressedSize)
		if flags&8 == 0 {
			return endOfContent == directoryOffset && localCRC == crc && localCompressed == compressedSize && localUncompressed == uncompressedSize
		}
		if (localCRC != 0 && localCRC != crc) || (localCompressed != 0 && localCompressed != compressedSize) || (localUncompressed != 0 && localUncompressed != uncompressedSize) {
			return false
		}
		descriptor := data[int(endOfContent):int(directoryOffset)]
		if len(descriptor) == 16 && binary.LittleEndian.Uint32(descriptor) == 0x08074b50 {
			descriptor = descriptor[4:]
		}
		return len(descriptor) == 12 && binary.LittleEndian.Uint32(descriptor) == crc &&
			binary.LittleEndian.Uint32(descriptor[4:]) == compressedSize && binary.LittleEndian.Uint32(descriptor[8:]) == uncompressedSize
	}
	return false
}

func validZIPExtra(extra []byte) bool {
	for len(extra) > 0 {
		if len(extra) < 4 || binary.LittleEndian.Uint16(extra) == 1 {
			return false
		}
		size := int(binary.LittleEndian.Uint16(extra[2:]))
		if size > len(extra)-4 {
			return false
		}
		extra = extra[4+size:]
	}
	return true
}

func validateJSON(ctx context.Context, content []byte) error {
	if err := validateSurrogates(ctx, content); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	if err := validateJSONValue(ctx, decoder, 0, "document", false); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return invalidArchive("trailing JSON")
	}
	return nil
}

func validateJSONValue(ctx context.Context, decoder *json.Decoder, depth int, kind string, nonNull bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > maxJSONDepth {
		return invalidArchive("JSON nesting limit exceeded")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if nonNull && token == nil {
		return invalidArchive("null end time")
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	if delimiter != '{' && delimiter != '[' {
		return invalidArchive("invalid JSON delimiter")
	}
	keys := make(map[string]bool)
	count := 0
	for decoder.More() {
		count++
		if delimiter == '[' && count > maxRecords {
			return invalidArchive("record limit exceeded")
		}
		if delimiter == '{' {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || keys[name] || !allowedArchiveField(kind, name) {
				return invalidArchive("invalid JSON key")
			}
			keys[name] = true
			child := ""
			if kind == "document" && (name == "activities" || name == "bookings") {
				child = name
			}
			if err := validateJSONValue(ctx, decoder, depth+1, child, kind == "booking" && name == "endtime"); err != nil {
				return err
			}
			continue
		}
		child := ""
		if kind == "activities" {
			child = "activity"
		} else if kind == "bookings" {
			child = "booking"
		}
		if err := validateJSONValue(ctx, decoder, depth+1, child, false); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

func allowedArchiveField(kind, name string) bool {
	switch kind {
	case "document":
		return name == "version" || name == "activities" || name == "bookings"
	case "activity":
		return name == "id" || name == "projectName" || name == "activityName" || name == "projectId" || name == "activityId" || name == "hidden"
	case "booking":
		return name == "id" || name == "bookingday" || name == "starttime" || name == "endtime" || name == "activity" || name == "comment"
	default:
		return false
	}
}

func validateSurrogates(ctx context.Context, content []byte) error {
	inString := false
	nextCheck := 0
	for index := 0; index < len(content); index++ {
		if index >= nextCheck {
			if err := ctx.Err(); err != nil {
				return err
			}
			nextCheck = index + 16*1024
		}
		if content[index] == '"' {
			inString = !inString
			continue
		}
		if !inString || content[index] != '\\' {
			continue
		}
		index++
		if index >= len(content) || content[index] != 'u' {
			continue
		}
		if index+4 >= len(content) {
			return invalidArchive("invalid Unicode escape")
		}
		value, err := strconv.ParseUint(string(content[index+1:index+5]), 16, 16)
		if err != nil {
			return invalidArchive("invalid Unicode escape")
		}
		index += 4
		if value >= 0xdc00 && value <= 0xdfff {
			return invalidArchive("isolated low surrogate")
		}
		if value >= 0xd800 && value <= 0xdbff {
			if index+6 >= len(content) || content[index+1] != '\\' || content[index+2] != 'u' {
				return invalidArchive("isolated high surrogate")
			}
			low, err := strconv.ParseUint(string(content[index+3:index+7]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return invalidArchive("invalid surrogate pair")
			}
			index += 6
		}
	}
	return nil
}
