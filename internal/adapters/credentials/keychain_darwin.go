package credentials

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <stdlib.h>
#include <string.h>

static CFMutableDictionaryRef query(const char *id) {
 CFMutableDictionaryRef q = CFDictionaryCreateMutable(NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
 CFStringRef account = CFStringCreateWithCString(NULL, id, kCFStringEncodingUTF8);
 CFDictionarySetValue(q, kSecClass, kSecClassGenericPassword);
 CFDictionarySetValue(q, kSecAttrService, CFSTR("cobo.agent.provider"));
 CFDictionarySetValue(q, kSecAttrAccount, account);
 CFRelease(account);
 return q;
}
static OSStatus storeKey(const char *id, const unsigned char *secret, int length) {
 CFMutableDictionaryRef q = query(id);
 CFDataRef data = CFDataCreate(NULL, secret, length);
 CFDictionarySetValue(q, kSecValueData, data);
 OSStatus status = SecItemAdd(q, NULL);
 CFRelease(data);
 CFRelease(q);
 return status;
}
static OSStatus readKey(const char *id, unsigned char **out, int *length) {
 CFMutableDictionaryRef q = query(id);
 CFDictionarySetValue(q, kSecReturnData, kCFBooleanTrue);
 CFTypeRef result = NULL;
 OSStatus status = SecItemCopyMatching(q, &result);
 CFRelease(q);
 if (status != errSecSuccess) return status;
 CFDataRef data = (CFDataRef)result;
 *length = (int)CFDataGetLength(data);
 *out = malloc(*length);
 if (*out == NULL) { CFRelease(result); return errSecAllocate; }
 memcpy(*out, CFDataGetBytePtr(data), *length);
 CFRelease(result);
 return status;
}
*/
import "C"

import (
	"fmt"
	"unsafe"
)

type Keychain struct{}

func (Keychain) Set(ref, value string) error {
	id := C.CString(ref)
	defer C.free(unsafe.Pointer(id))
	raw := C.CBytes([]byte(value))
	defer C.free(raw)
	if status := C.storeKey(id, (*C.uchar)(raw), C.int(len(value))); status != 0 {
		return fmt.Errorf("macOS Keychain error %d", status)
	}
	return nil
}
func (Keychain) Get(ref string) (string, error) {
	id := C.CString(ref)
	defer C.free(unsafe.Pointer(id))
	var data *C.uchar
	var n C.int
	if status := C.readKey(id, &data, &n); status != 0 {
		return "", fmt.Errorf("macOS Keychain error %d", status)
	}
	defer C.free(unsafe.Pointer(data))
	return string(C.GoBytes(unsafe.Pointer(data), n)), nil
}
