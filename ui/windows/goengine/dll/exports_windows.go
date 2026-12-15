//go:build windows

package main

/*
#include <stdlib.h>
#include <stdint.h>

typedef void (*bounce_event_cb)(const char* event_type, const char* payload_json, int32_t payload_len);

static void invoke_event_cb(bounce_event_cb cb, const char* event_type, const char* payload_json, int32_t payload_len) {
	if (cb != NULL) {
		cb(event_type, payload_json, payload_len);
	}
}
*/
import "C"

import (
	"encoding/json"
	"io"
	"unsafe"

	"github.com/bounce-chat/bounce/ui/windows/goengine"
)

type statusResult struct {
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

func statusJSON(code, errMsg string) *C.char {
	if code == "" && errMsg == "" {
		return nil
	}
	b, _ := json.Marshal(statusResult{Code: code, Error: errMsg})
	return C.CString(string(b))
}

func errCString(err error) *C.char {
	if err == nil {
		return nil
	}
	return C.CString(err.Error())
}

func bytesFromPtr(ptr unsafe.Pointer, length C.int32_t) []byte {
	if ptr == nil || length <= 0 {
		return nil
	}
	return C.GoBytes(ptr, C.int(length))
}

//export bounce_binding_version
func bounce_binding_version() C.int32_t {
	return C.int32_t(goengine.BindingVersion)
}

//export bounce_free
func bounce_free(ptr unsafe.Pointer) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export bounce_config_directory
func bounce_config_directory() *C.char {
	return C.CString(goengine.ConfigDirectory())
}

//export bounce_new_id
func bounce_new_id() *C.char {
	return C.CString(goengine.NewID())
}

//export bounce_start_encrypted
func bounce_start_encrypted() {
	goengine.StartEncryptedDevice()
}

//export bounce_open
func bounce_open(password *C.char, cb C.bounce_event_cb) *C.char {
	pw := ""
	if password != nil {
		pw = C.GoString(password)
	}
	code, errMsg := goengine.Default().Open(pw, func(eventType string, payload []byte) {
		cType := C.CString(eventType)
		var cPayload *C.char
		if len(payload) > 0 {
			cPayload = (*C.char)(C.CBytes(payload))
		}
		C.invoke_event_cb(cb, cType, cPayload, C.int32_t(len(payload)))
		C.free(unsafe.Pointer(cType))
		if cPayload != nil {
			C.free(unsafe.Pointer(cPayload))
		}
	})
	return statusJSON(code, errMsg)
}

//export bounce_recover
func bounce_recover(recoveryCode *C.char, newPassword *C.char) *C.char {
	rc, np := "", ""
	if recoveryCode != nil {
		rc = C.GoString(recoveryCode)
	}
	if newPassword != nil {
		np = C.GoString(newPassword)
	}
	code, errMsg := goengine.Recover(rc, np)
	return statusJSON(code, errMsg)
}

//export bounce_reset
func bounce_reset() *C.char {
	code, errMsg := goengine.Reset()
	return statusJSON(code, errMsg)
}

//export bounce_shutdown
func bounce_shutdown() {
	goengine.Default().Shutdown()
}

//export bounce_command
func bounce_command(cmd *C.char, argsJSON *C.char) *C.char {
	c := ""
	if cmd != nil {
		c = C.GoString(cmd)
	}
	a := "{}"
	if argsJSON != nil {
		a = C.GoString(argsJSON)
	}
	return errCString(goengine.Default().Command(c, a))
}

//export bounce_version_string
func bounce_version_string() *C.char {
	return C.CString(goengine.Default().VersionString())
}

//export bounce_current_user_id
func bounce_current_user_id() *C.char {
	return C.CString(goengine.Default().CurrentUserID())
}

//export bounce_network_online
func bounce_network_online() C.int32_t {
	if goengine.Default().NetworkOnline() {
		return 1
	}
	return 0
}

//export bounce_cancel_sync_request
func bounce_cancel_sync_request() C.int32_t {
	if goengine.Default().CancelSyncRequest() {
		return 1
	}
	return 0
}

//export bounce_set_profile
func bounce_set_profile(profileName *C.char, deviceName *C.char, imgPtr unsafe.Pointer, imgLen C.int32_t, actionID *C.char) *C.char {
	return errCString(goengine.Default().SetProfile(
		C.GoString(profileName),
		bytesFromPtr(imgPtr, imgLen),
		C.GoString(deviceName),
		C.GoString(actionID),
	))
}

//export bounce_update_profile_image
func bounce_update_profile_image(imgPtr unsafe.Pointer, imgLen C.int32_t, actionID *C.char) *C.char {
	return errCString(goengine.Default().UpdateProfileImage(
		bytesFromPtr(imgPtr, imgLen),
		C.GoString(actionID),
	))
}

//export bounce_set_group_image
func bounce_set_group_image(groupID *C.char, imgPtr unsafe.Pointer, imgLen C.int32_t, actionID *C.char) *C.char {
	return errCString(goengine.Default().SetGroupImage(
		C.GoString(groupID),
		bytesFromPtr(imgPtr, imgLen),
		C.GoString(actionID),
	))
}

//export bounce_create_group
func bounce_create_group(argsJSON *C.char, imgPtr unsafe.Pointer, imgLen C.int32_t, actionID *C.char) *C.char {
	return errCString(goengine.Default().CreateGroup(
		C.GoString(argsJSON),
		bytesFromPtr(imgPtr, imgLen),
		C.GoString(actionID),
	))
}

//export bounce_set_notification_icon
func bounce_set_notification_icon(threadID *C.char, iconPtr unsafe.Pointer, iconLen C.int32_t) *C.char {
	return errCString(goengine.Default().SetNotificationIcon(
		C.GoString(threadID),
		bytesFromPtr(iconPtr, iconLen),
	))
}

//export bounce_file_status
func bounce_file_status(fileID *C.char) C.int32_t {
	mask, err := goengine.Default().FileStatus(C.GoString(fileID))
	if err != nil {
		return -1
	}
	return C.int32_t(mask)
}

//export bounce_get_file_data
func bounce_get_file_data(fileID *C.char, outLen *C.int32_t, outErr **C.char) unsafe.Pointer {
	data, err := goengine.Default().GetFileData(C.GoString(fileID))
	if err != nil {
		if outErr != nil {
			*outErr = C.CString(err.Error())
		}
		if outLen != nil {
			*outLen = 0
		}
		return nil
	}
	if outLen != nil {
		*outLen = C.int32_t(len(data))
	}
	if len(data) == 0 {
		return nil
	}
	return C.CBytes(data)
}

//export bounce_get_file_path
func bounce_get_file_path(fileID *C.char, outErr **C.char) *C.char {
	p, err := goengine.Default().GetFilePath(C.GoString(fileID))
	if err != nil {
		if outErr != nil {
			*outErr = C.CString(err.Error())
		}
		return nil
	}
	return C.CString(p)
}

//export bounce_file_open
func bounce_file_open(fileID *C.char, outSize *C.int64_t, outErr **C.char) C.uint64_t {
	handle, size, err := goengine.Default().OpenFileHandle(C.GoString(fileID))
	if err != nil {
		if outErr != nil {
			*outErr = C.CString(err.Error())
		}
		return 0
	}
	if outSize != nil {
		*outSize = C.int64_t(size)
	}
	return C.uint64_t(handle)
}

//export bounce_file_read_at
func bounce_file_read_at(handle C.uint64_t, offset C.int64_t, buf unsafe.Pointer, bufLen C.int32_t) C.int32_t {
	if buf == nil || bufLen <= 0 {
		return 0
	}
	dst := unsafe.Slice((*byte)(buf), int(bufLen))
	n, err := goengine.ReadFileAt(uint64(handle), int64(offset), dst)
	if n > 0 {
		return C.int32_t(n)
	}
	if err == io.EOF {
		return 0
	}
	return -1
}

//export bounce_file_close
func bounce_file_close(handle C.uint64_t) {
	goengine.CloseFileReader(uint64(handle))
}

//export bounce_decode_image_bgra
func bounce_decode_image_bgra(
	dataPtr unsafe.Pointer,
	dataLen C.int32_t,
	maxDim C.int32_t,
	outW *C.int32_t,
	outH *C.int32_t,
	outOrigW *C.int32_t,
	outOrigH *C.int32_t,
	outLen *C.int32_t,
	outErr **C.char,
) unsafe.Pointer {
	data := bytesFromPtr(dataPtr, dataLen)
	bgra, w, h, ow, oh, err := goengine.DecodeImageBGRA(data, int(maxDim))
	if err != nil {
		if outErr != nil {
			*outErr = C.CString(err.Error())
		}
		return nil
	}
	if outW != nil {
		*outW = C.int32_t(w)
	}
	if outH != nil {
		*outH = C.int32_t(h)
	}
	if outOrigW != nil {
		*outOrigW = C.int32_t(ow)
	}
	if outOrigH != nil {
		*outOrigH = C.int32_t(oh)
	}
	if outLen != nil {
		*outLen = C.int32_t(len(bgra))
	}
	if len(bgra) == 0 {
		return nil
	}
	return C.CBytes(bgra)
}

//export bounce_detect_image_ext
func bounce_detect_image_ext(dataPtr unsafe.Pointer, dataLen C.int32_t) *C.char {
	return C.CString(goengine.DetectImageExt(bytesFromPtr(dataPtr, dataLen)))
}

//export bounce_decode_blurhash_bgra
func bounce_decode_blurhash_bgra(hash *C.char, reqW C.int32_t, reqH C.int32_t, outW *C.int32_t, outH *C.int32_t, outLen *C.int32_t) unsafe.Pointer {
	bgra, w, h, err := goengine.DecodeBlurHashBGRA(C.GoString(hash), int(reqW), int(reqH))
	if err != nil || len(bgra) == 0 {
		return nil
	}
	if outW != nil {
		*outW = C.int32_t(w)
	}
	if outH != nil {
		*outH = C.int32_t(h)
	}
	if outLen != nil {
		*outLen = C.int32_t(len(bgra))
	}
	return C.CBytes(bgra)
}

//export bounce_encode_qr_png
func bounce_encode_qr_png(text *C.char, size C.int32_t, outLen *C.int32_t) unsafe.Pointer {
	pngBytes, err := goengine.EncodeQRPNG(C.GoString(text), int(size))
	if err != nil || len(pngBytes) == 0 {
		return nil
	}
	if outLen != nil {
		*outLen = C.int32_t(len(pngBytes))
	}
	return C.CBytes(pngBytes)
}

//export bounce_decode_qr_bgra
func bounce_decode_qr_bgra(bgraPtr unsafe.Pointer, w C.int32_t, h C.int32_t) *C.char {
	if bgraPtr == nil || w <= 0 || h <= 0 {
		return nil
	}
	n := int(w) * int(h) * 4
	bgra := unsafe.Slice((*byte)(bgraPtr), n)
	text, ok := goengine.DecodeQRBGRA(bgra, int(w), int(h))
	if !ok {
		return nil
	}
	return C.CString(text)
}

func main() {}
