//go:build darwin && cgo

package main

/*
#cgo LDFLAGS: -framework SystemConfiguration -framework CoreFoundation
#include <SystemConfiguration/SystemConfiguration.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>
#include <string.h>

typedef struct { SCPreferencesRef prefs; SCNetworkSetRef set; CFArrayRef services; } dnsctx;
static char *str(CFStringRef s) {
 if (!s || CFGetTypeID(s)!=CFStringGetTypeID()) return NULL;
 CFIndex n=CFStringGetMaximumSizeForEncoding(CFStringGetLength(s),kCFStringEncodingUTF8)+1;
 char *p=malloc(n); if (!p) return NULL;
 if (!CFStringGetCString(s,p,n,kCFStringEncodingUTF8)) { free(p); return NULL; } return p;
}
static char *scerror(void) { const char *s=SCErrorString(SCError()); return strdup(s ? s : "SystemConfiguration error"); }
static dnsctx *openctx(char **err) {
 dnsctx *c=calloc(1,sizeof(*c)); if (!c) { *err=strdup("out of memory"); return NULL; }
 c->prefs=SCPreferencesCreate(NULL, CFSTR("Namely"), NULL);
 if (!c->prefs || !SCPreferencesLock(c->prefs,true)) { *err=scerror(); if(c->prefs) CFRelease(c->prefs); free(c); return NULL; }
 c->set=SCNetworkSetCopyCurrent(c->prefs);
 if (!c->set) { *err=scerror(); SCPreferencesUnlock(c->prefs); CFRelease(c->prefs); free(c); return NULL; }
 c->services=SCNetworkSetCopyServices(c->set);
 if (!c->services) { *err=scerror(); CFRelease(c->set); SCPreferencesUnlock(c->prefs); CFRelease(c->prefs); free(c); return NULL; }
 return c;
}
static int closectx(dnsctx *c) { int ok=SCPreferencesUnlock(c->prefs); CFRelease(c->services); CFRelease(c->set); CFRelease(c->prefs); free(c); return ok; }
static char *location(dnsctx *c) { return str(SCNetworkSetGetSetID(c->set)); }
static int count(dnsctx *c) { return (int)CFArrayGetCount(c->services); }
static SCNetworkServiceRef svc(dnsctx *c,int i) { return (SCNetworkServiceRef)CFArrayGetValueAtIndex(c->services,i); }
static char *serviceid(dnsctx *c,int i) { return str(SCNetworkServiceGetServiceID(svc(c,i))); }
static char *kind(dnsctx *c,int i) { SCNetworkInterfaceRef x=SCNetworkServiceGetInterface(svc(c,i)); return x ? str(SCNetworkInterfaceGetInterfaceType(x)) : NULL; }
static char *bsd(dnsctx *c,int i) { SCNetworkInterfaceRef x=SCNetworkServiceGetInterface(svc(c,i)); return x ? str(SCNetworkInterfaceGetBSDName(x)) : NULL; }
static int enabled(dnsctx *c,int i) { return SCNetworkServiceGetEnabled(svc(c,i)); }
static int underlying(dnsctx *c,int i) { SCNetworkInterfaceRef x=SCNetworkServiceGetInterface(svc(c,i)); return !x || SCNetworkInterfaceGetInterface(x)!=NULL; }
static SCNetworkProtocolRef protocol(dnsctx *c,int i) { return SCNetworkServiceCopyProtocol(svc(c,i),kSCNetworkProtocolTypeDNS); }
static CFDictionaryRef getconfig(SCNetworkProtocolRef p) { return SCNetworkProtocolGetConfiguration(p); }
static int rawempty(CFTypeRef root, CFStringRef id) {
 if (!root || CFGetTypeID(root)!=CFDictionaryGetTypeID() || !id || CFStringGetLength(id)==0) return 0;
 CFTypeRef service=CFDictionaryGetValue((CFDictionaryRef)root,id);
 if (!service || CFGetTypeID(service)!=CFDictionaryGetTypeID()) return 0;
 CFTypeRef dns=CFDictionaryGetValue((CFDictionaryRef)service,kSCEntNetDNS);
 return dns && CFGetTypeID(dns)==CFDictionaryGetTypeID() && CFDictionaryGetCount((CFDictionaryRef)dns)==0;
}
static int rawemptyservice(dnsctx *c,int i) {
 return rawempty(SCPreferencesGetValue(c->prefs,kSCPrefNetworkServices),SCNetworkServiceGetServiceID(svc(c,i)));
}
static int fixtureempty(int mode) {
 CFMutableDictionaryRef root=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 CFMutableDictionaryRef service=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 CFMutableDictionaryRef dns=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 if(mode==1) CFDictionarySetValue(dns,CFSTR("x"),CFSTR("value"));
 if(mode!=2) CFDictionarySetValue(service,kSCEntNetDNS,mode==4 ? (CFTypeRef)CFSTR("bad") : (CFTypeRef)dns);
 if(mode!=3) CFDictionarySetValue(root,CFSTR("service"),mode==5 ? (CFTypeRef)CFSTR("bad") : (CFTypeRef)service);
 int result=rawempty(mode==6 ? (CFTypeRef)CFSTR("bad") : (CFTypeRef)root,CFSTR("service"));
 CFRelease(dns); CFRelease(service); CFRelease(root); return result;
}
static int protocolenabled(SCNetworkProtocolRef p) { return SCNetworkProtocolGetEnabled(p); }
static int scoped(CFDictionaryRef d) {
 if (!d) return 0;
 return CFDictionaryContainsKey(d,kSCPropNetDNSSupplementalMatchDomains) || CFDictionaryContainsKey(d,kSCPropNetDNSSupplementalMatchOrders) || CFDictionaryContainsKey(d,kSCPropInterfaceName) || CFDictionaryContainsKey(d,CFSTR("Scoped"));
}
static int addresses(CFDictionaryRef d, CFArrayRef *a) {
 *a=NULL; if(!d) return 0;
 CFTypeRef v=CFDictionaryGetValue(d,kSCPropNetDNSServerAddresses); if(!v) return 0;
 if(CFGetTypeID(v)!=CFArrayGetTypeID()) return -1; *a=(CFArrayRef)v; return 1;
}
static int arrcount(CFArrayRef a) { return (int)CFArrayGetCount(a); }
static char *arrstr(CFArrayRef a,int i) { return str((CFStringRef)CFArrayGetValueAtIndex(a,i)); }
static CFMutableArrayRef newarr(void) { return CFArrayCreateMutable(NULL,0,&kCFTypeArrayCallBacks); }
static int appendstr(CFMutableArrayRef a,const char *s) { CFStringRef v=CFStringCreateWithCString(NULL,s,kCFStringEncodingUTF8); if(!v) return 0; CFArrayAppendValue(a,v); CFRelease(v); return 1; }
static int writeaddresses(SCNetworkProtocolRef p,CFDictionaryRef old,int present,CFArrayRef a) {
 if(!p) return 0;
 CFMutableDictionaryRef d=old ? CFDictionaryCreateMutableCopy(NULL,0,old) : CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 if(!d) return 0;
 if(present) CFDictionarySetValue(d,kSCPropNetDNSServerAddresses,a); else CFDictionaryRemoveValue(d,kSCPropNetDNSServerAddresses);
 int ok=SCNetworkProtocolSetConfiguration(p,d); CFRelease(d); return ok;
}
static int commit(dnsctx *c) { return SCPreferencesCommitChanges(c->prefs); }
static int apply(dnsctx *c) { return SCPreferencesApplyChanges(c->prefs); }
*/
import "C"

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"unsafe"
)

type systemDNSPreferences struct{}

func newSystemDNSPreferences() dnsPreferences { return systemDNSPreferences{} }

// eligibleDNSService excludes common virtual and scoped services. An interface
// that impersonates a direct physical Ethernet service cannot be distinguished
// by these properties and requires operator selection outside this adapter.
func eligibleDNSService(kind, bsd string, enabled, underlying, scoped bool) bool {
	if !enabled || underlying || scoped || (kind != "Ethernet" && kind != "IEEE80211") || !strings.HasPrefix(bsd, "en") || len(bsd) == 2 {
		return false
	}
	for _, c := range bsd[2:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
func take(p *C.char) string {
	if p == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(p))
	return C.GoString(p)
}
func scError(action string) error { return fmt.Errorf("%s: %s", action, take(C.scerror())) }
func (systemDNSPreferences) Transaction(fn func(dnsSnapshot) (dnsSnapshot, error)) (err error) {
	var e *C.char
	c := C.openctx(&e)
	if c == nil {
		return fmt.Errorf("open DNS preferences: %s", take(e))
	}
	defer func() {
		if C.closectx(c) == 0 {
			err = errors.Join(err, errors.New("unlock DNS preferences failed"))
		}
	}()
	loc := take(C.location(c))
	if loc == "" {
		return errors.New("missing active location ID")
	}
	before := dnsSnapshot{}
	protocols := map[dnsServiceID]C.SCNetworkProtocolRef{}
	configs := map[dnsServiceID]C.CFDictionaryRef{}
	defer func() {
		for _, p := range protocols {
			if p != 0 {
				C.CFRelease(C.CFTypeRef(p))
			}
		}
	}()
	for i := 0; i < int(C.count(c)); i++ {
		ci := C.int(i)
		k, b := take(C.kind(c, ci)), take(C.bsd(c, ci))
		p := C.protocol(c, ci)
		if !eligibleDNSService(k, b, C.enabled(c, ci) != 0, C.underlying(c, ci) != 0, false) {
			if p != 0 {
				C.CFRelease(C.CFTypeRef(p))
			}
			continue
		}
		if p == 0 {
			return errors.New("DNS protocol missing or unreadable for eligible service")
		}
		config := C.getconfig(p)
		if config != 0 && C.scoped(config) != 0 {
			C.CFRelease(C.CFTypeRef(p))
			continue
		}
		if C.protocolenabled(p) == 0 {
			C.CFRelease(C.CFTypeRef(p))
			return errors.New("DNS protocol disabled for eligible service")
		}
		// A NULL getter is ambiguous. Accept only a separately verified empty raw DNS dictionary.
		if config == 0 && C.rawemptyservice(c, ci) == 0 {
			C.CFRelease(C.CFTypeRef(p))
			return errors.New("DNS protocol configuration absent or unreadable")
		}
		id := dnsServiceID{Location: loc, Service: take(C.serviceid(c, ci))}
		if id.Service == "" {
			if p != 0 {
				C.CFRelease(C.CFTypeRef(p))
			}
			return errors.New("missing service ID")
		}
		if _, ok := protocols[id]; ok {
			if p != 0 {
				C.CFRelease(C.CFTypeRef(p))
			}
			return errors.New("duplicate service ID")
		}
		protocols[id] = p
		configs[id] = config
		var a C.CFArrayRef
		present := C.addresses(config, &a)
		if present < 0 {
			return errors.New("invalid DNS server addresses")
		}
		v := dnsAddresses{Present: present == 1}
		if present == 1 {
			v.Servers = make([]string, 0, int(C.arrcount(a)))
			for j := 0; j < int(C.arrcount(a)); j++ {
				s := take(C.arrstr(a, C.int(j)))
				if s == "" {
					return errors.New("invalid DNS server address")
				}
				v.Servers = append(v.Servers, s)
			}
		}
		before[id] = v
	}
	next, err := fn(cloneDNS(before))
	if err != nil {
		return err
	}
	changed := false
	for id, v := range next {
		old, ok := before[id]
		if !ok {
			return fmt.Errorf("unknown DNS service %v", id)
		}
		if reflect.DeepEqual(old, v) {
			continue
		}
		if protocols[id] == 0 {
			return fmt.Errorf("DNS protocol unavailable for service %v", id)
		}
		a := C.newarr()
		if a == 0 {
			return errors.New("allocate DNS addresses")
		}
		for _, s := range v.Servers {
			cs := C.CString(s)
			ok := C.appendstr(a, cs)
			C.free(unsafe.Pointer(cs))
			if ok == 0 {
				C.CFRelease(C.CFTypeRef(a))
				return errors.New("invalid DNS address encoding")
			}
		}
		present := C.int(0)
		if v.Present {
			present = 1
		}
		okWrite := C.writeaddresses(protocols[id], configs[id], present, C.CFArrayRef(a))
		C.CFRelease(C.CFTypeRef(a))
		if okWrite == 0 {
			return scError("set DNS addresses")
		}
		changed = true
	}
	return finishDNSPreferences(changed, func() error {
		if C.commit(c) == 0 {
			return scError("commit DNS preferences")
		}
		return nil
	}, func() error {
		if C.apply(c) == 0 {
			return scError("apply DNS preferences")
		}
		return nil
	})
}

func finishDNSPreferences(changed bool, commit, apply func() error) error {
	if changed {
		if err := commit(); err != nil {
			return err
		}
	}
	return apply()
}

func testRawEmptyDNS(fixture int) bool { return C.fixtureempty(C.int(fixture)) != 0 }
