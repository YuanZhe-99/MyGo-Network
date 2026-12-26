// Package landisc implements unified, zero-custom-port RFC 6762 / RFC 6763 LAN
// mDNS / DNS-SD service discovery (_mygo._tcp.local.) over shared SO_REUSEADDR /
// SO_REUSEPORT sockets with proxy-clean interface filtering via netaddr and
// strict zero-polling battery lifecycle guarantees.
package landisc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

const (
	// ServiceDomain is the shared RFC 6763 DNS-SD service type for all MyGo LAN services.
	ServiceDomain = "_mygo._tcp.local."
	// DNSSDMetaQueryDomain is the standard RFC 6763 service-type enumeration meta-query name.
	DNSSDMetaQueryDomain = "_services._dns-sd._udp.local."
	// ProtocolVersion is the TXT record schema version emitted in v=1.
	ProtocolVersion = "1"
	// DefaultTTLSeconds is the RFC 6762 resource record TTL (120s) for active advertisements.
	DefaultTTLSeconds uint32 = 120

	// MaxMetaEntries caps non-secret meta.<k>=<v> entries carried in mDNS TXT records.
	MaxMetaEntries = 6
	// MaxMetaEntryBytes caps each encoded "meta.<k>=<v>" TXT string in bytes.
	MaxMetaEntryBytes = 96
	// maxMetaKeyLen caps each metadata key length in bytes.
	maxMetaKeyLen = 32
	// maxDisplayNameBytes caps sanitized display names in TXT records.
	maxDisplayNameBytes = 96
	// maxShortFieldBytes caps svc, app, and plat TXT fields.
	maxShortFieldBytes = 64

	// TypeA is DNS RR type A (IPv4 address).
	TypeA uint16 = 1
	// TypeAAAA identifies native IPv6 address records.
	TypeAAAA uint16 = 28
	// TypePTR is DNS RR type PTR (domain name pointer).
	TypePTR uint16 = 12
	// TypeTXT is DNS RR type TXT (character-string metadata).
	TypeTXT uint16 = 16
	// TypeSRV is DNS RR type SRV (service location).
	TypeSRV uint16 = 33
	// TypeANY is DNS QTYPE ANY (*).
	TypeANY uint16 = 255

	// ClassIN is DNS class IN (Internet).
	ClassIN uint16 = 1
	// ClassQU is the RFC 6762 QCLASS unicast-response bit (0x8000 | ClassIN).
	ClassQU uint16 = 0x8001
	// ClassCacheFlush is the RFC 6762 RR cache-flush bit (0x8000 | ClassIN).
	ClassCacheFlush uint16 = 0x8001

	dnsFlagResponse   uint16 = 0x8400 // QR=1, AA=1
	dnsHeaderLen             = 12
	maxDNSNameBytes          = 255
	maxDNSLabelBytes         = 63
	maxPointerJumps          = 16
	maxRecordCount           = 128
	maxServiceLabel          = 32
	maxTXTPacketBytes        = 1400
)

var (
	// ErrMalformedPacket reports a truncated, cyclic, or syntactically invalid DNS/mDNS packet.
	ErrMalformedPacket = errors.New("landisc: malformed DNS packet")
	// ErrInvalidAdvertisement reports an incomplete or invalid service advertisement.
	ErrInvalidAdvertisement = errors.New("landisc: invalid advertisement")
)

// Question represents one parsed DNS question entry.
type Question struct {
	Name    string
	Type    uint16
	Class   uint16 // Raw QCLASS including RFC 6762 QU bit (0x8000).
	Unicast bool   // True when RFC 6762 QU bit is set.
}

// ResourceRecord represents one parsed or encoded DNS resource record.
type ResourceRecord struct {
	Name       string
	Type       uint16
	Class      uint16
	TTL        uint32
	Target     string   // Populated for PTR and SRV records.
	Priority   uint16   // Populated for SRV records.
	Weight     uint16   // Populated for SRV records.
	Port       uint16   // Populated for SRV records.
	TXT        []string // Populated for TXT records.
	IPv4       net.IP   // Populated for A records.
	IPv6       net.IP   // Populated for AAAA records.
	RawRData   []byte   // Raw RDATA for unrecognized record types.
	CacheFlush bool
}

// Message represents a decoded or constructed DNS / mDNS message.
type Message struct {
	ID          uint16
	Flags       uint16
	Questions   []Question
	Answers     []ResourceRecord
	Authorities []ResourceRecord
	Additionals []ResourceRecord
}

// IsResponse reports whether the DNS QR bit is set.
func (m Message) IsResponse() bool {
	return (m.Flags & 0x8000) != 0
}

// IsQuery reports whether the DNS QR bit is clear and at least one question is present.
func (m Message) IsQuery() bool {
	return (m.Flags&0x8000) == 0 && len(m.Questions) > 0
}

// AllRecords returns Answers followed by Additionals for uniform response parsing.
func (m Message) AllRecords() []ResourceRecord {
	out := make([]ResourceRecord, 0, len(m.Answers)+len(m.Additionals))
	out = append(out, m.Answers...)
	out = append(out, m.Additionals...)
	return out
}

// FormatInstanceName builds the canonical RFC 6763 instance FQDN
// "<svc>-<16hexNodeID>._mygo._tcp.local." for service and id.
// Inputs: service identifier (sanitized to a lowercase DNS label prefix) and non-zero NodeID.
// Returns: canonical lowercase FQDN with trailing dot, or "" if id is zero.
func FormatInstanceName(service string, id nodeid.NodeID) string {
	if id.IsZero() {
		return ""
	}
	return instanceLabel(service, id) + "." + ServiceDomain
}

// FormatTargetHost builds the canonical RFC 6762 target host FQDN
// "<svc>-<16hexNodeID>.local." for service and id.
// Inputs: service identifier and non-zero NodeID.
// Returns: canonical lowercase FQDN with trailing dot, or "" if id is zero.
func FormatTargetHost(service string, id nodeid.NodeID) string {
	if id.IsZero() {
		return ""
	}
	return instanceLabel(service, id) + ".local."
}

// ParseInstanceName extracts the sanitized service label and 64-bit NodeID from a
// "<svc>-<16hexNodeID>._mygo._tcp.local." instance FQDN.
// Returns: service label, parsed NodeID, and ok=true when valid.
func ParseInstanceName(fqdn string) (string, nodeid.NodeID, bool) {
	norm := normalizeDNSName(fqdn)
	suffix := "." + ServiceDomain
	if !strings.HasSuffix(norm, suffix) {
		return "", nodeid.NodeID{}, false
	}
	label := strings.TrimSuffix(norm, suffix)
	if label == "" || strings.Contains(label, ".") {
		return "", nodeid.NodeID{}, false
	}
	idx := strings.LastIndexByte(label, '-')
	if idx <= 0 || len(label)-idx-1 != nodeid.HexLen {
		return "", nodeid.NodeID{}, false
	}
	id, err := nodeid.Parse(label[idx+1:])
	if err != nil {
		return "", nodeid.NodeID{}, false
	}
	return label[:idx], id, true
}

// instanceLabel builds "<svc>-<16hexNodeID>" safely within the 63-byte DNS label limit.
func instanceLabel(service string, id nodeid.NodeID) string {
	svc := sanitizeServiceLabel(service)
	if svc == "" {
		svc = "mygo"
	}
	return svc + "-" + id.Hex()
}

// sanitizeServiceLabel normalizes raw into a DNS-safe lowercase [a-z0-9-] label <= 32 bytes.
func sanitizeServiceLabel(raw string) string {
	var b strings.Builder
	prevHyphen := true
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevHyphen = false
		case r == '-' || r == '_' || r == '.' || unicode.IsSpace(r):
			if !prevHyphen {
				b.WriteByte('-')
				prevHyphen = true
			}
		}
		if b.Len() >= maxServiceLabel {
			break
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// SanitizeTXTField trims whitespace, strips ASCII/Unicode control characters,
// and truncates safely on UTF-8 rune boundaries to at most maxBytes bytes.
func SanitizeTXTField(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	for _, r := range trimmed {
		if isControlRune(r) {
			continue
		}
		rLen := utf8.RuneLen(r)
		if rLen <= 0 || b.Len()+rLen > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// SanitizeMeta validates and returns a deterministic, bounded copy of meta
// containing at most MaxMetaEntries (6) non-secret entries, each with a safe
// key ([a-zA-Z0-9._-], <= 32 chars), zero control characters, and encoded
// "meta.<k>=<v>" length <= MaxMetaEntryBytes (96).
func SanitizeMeta(meta map[string]string) map[string]string {
	if len(meta) == 0 {
		return nil
	}
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make(map[string]string, min(len(keys), MaxMetaEntries))
	for _, rawKey := range keys {
		if len(out) >= MaxMetaEntries {
			break
		}
		k := strings.TrimSpace(rawKey)
		if !isValidMetaKey(k) {
			continue
		}
		v := strings.TrimSpace(meta[rawKey])
		if containsControlChar(v) {
			continue
		}
		if len("meta.")+len(k)+1+len(v) > MaxMetaEntryBytes {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// BuildTXTRecords encodes an Advertisement into RFC 6763 key=value TXT character-strings:
// v=1, svc=<service>, app=<appID>, nid=<16hexNodeID>, name=<sanitizedDisplayName>,
// plat=<platform>, and up to 6 sorted meta.<k>=<v> entries (each <= 96 bytes).
func BuildTXTRecords(ad Advertisement) ([]string, error) {
	if ad.NodeID.IsZero() {
		return nil, fmt.Errorf("%w: zero node_id", ErrInvalidAdvertisement)
	}
	svc := SanitizeTXTField(ad.Service, maxShortFieldBytes)
	if svc == "" {
		return nil, fmt.Errorf("%w: empty service", ErrInvalidAdvertisement)
	}
	out := []string{
		"v=" + ProtocolVersion,
		"svc=" + svc,
	}
	if app := SanitizeTXTField(ad.AppID, maxShortFieldBytes); app != "" {
		out = append(out, "app="+app)
	}
	out = append(out, "nid="+ad.NodeID.Hex())
	if name := SanitizeTXTField(ad.DisplayName, maxDisplayNameBytes); name != "" {
		out = append(out, "name="+name)
	}
	if plat := strings.ToLower(SanitizeTXTField(ad.Platform, 32)); plat != "" {
		out = append(out, "plat="+plat)
	}
	cleanMeta := SanitizeMeta(ad.Meta)
	if len(cleanMeta) > 0 {
		keys := make([]string, 0, len(cleanMeta))
		for k := range cleanMeta {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, "meta."+k+"="+cleanMeta[k])
		}
	}
	return out, nil
}

// parsedTXT holds validated fields extracted from an mDNS TXT RR.
type parsedTXT struct {
	Version     string
	Service     string
	AppID       string
	NodeID      nodeid.NodeID
	DisplayName string
	Platform    string
	Meta        map[string]string
}

// parseTXTRecords validates and parses MyGo TXT key=value pairs, rejecting control
// characters, unknown schema versions, invalid NodeIDs, and oversized metadata.
func parseTXTRecords(entries []string) (parsedTXT, bool) {
	var p parsedTXT
	var metaKeys []string
	rawMeta := map[string]string{}

	for _, entry := range entries {
		if entry == "" || len(entry) > 255 || containsControlChar(entry) {
			return parsedTXT{}, false
		}
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(entry[:eq])
		v := strings.TrimSpace(entry[eq+1:])
		switch k {
		case "v":
			p.Version = v
		case "svc":
			if len(v) <= maxShortFieldBytes {
				p.Service = v
			}
		case "app":
			if len(v) <= maxShortFieldBytes {
				p.AppID = v
			}
		case "nid":
			id, err := nodeid.Parse(v)
			if err != nil {
				return parsedTXT{}, false
			}
			p.NodeID = id
		case "name":
			p.DisplayName = SanitizeTXTField(v, maxDisplayNameBytes)
		case "plat":
			if len(v) <= 32 {
				p.Platform = strings.ToLower(v)
			}
		default:
			if strings.HasPrefix(k, "meta.") && len(entry) <= MaxMetaEntryBytes {
				mk := strings.TrimPrefix(k, "meta.")
				if isValidMetaKey(mk) {
					if _, exists := rawMeta[mk]; !exists {
						metaKeys = append(metaKeys, mk)
					}
					rawMeta[mk] = v
				}
			}
		}
	}

	if p.Version != ProtocolVersion || p.NodeID.IsZero() || p.Service == "" {
		return parsedTXT{}, false
	}
	if len(metaKeys) > 0 {
		sort.Strings(metaKeys)
		if len(metaKeys) > MaxMetaEntries {
			metaKeys = metaKeys[:MaxMetaEntries]
		}
		p.Meta = make(map[string]string, len(metaKeys))
		for _, mk := range metaKeys {
			p.Meta[mk] = rawMeta[mk]
		}
	}
	return p, true
}

// EncodeQuery encodes a single-question mDNS query packet (such as PTR _mygo._tcp.local.).
// Inputs: id (0 for standard mDNS), domain name, qtype (e.g. TypePTR), and unicastResponse (QU bit).
// Returns: serialized DNS UDP payload bytes.
func EncodeQuery(id uint16, domain string, qtype uint16, unicastResponse bool) ([]byte, error) {
	qname, err := encodeDNSName(domain)
	if err != nil {
		return nil, err
	}
	qclass := ClassIN
	if unicastResponse {
		qclass = ClassQU
	}
	buf := make([]byte, dnsHeaderLen, dnsHeaderLen+len(qname)+4)
	binary.BigEndian.PutUint16(buf[0:2], id)
	binary.BigEndian.PutUint16(buf[2:4], 0) // Standard query
	binary.BigEndian.PutUint16(buf[4:6], 1) // QDCOUNT = 1
	buf = append(buf, qname...)
	buf = binary.BigEndian.AppendUint16(buf, qtype)
	buf = binary.BigEndian.AppendUint16(buf, qclass)
	return buf, nil
}

// EncodeResponse encodes a DNS/mDNS response message carrying Answers and Additionals.
// Inputs: id (0 for multicast mDNS; echoed request ID for legacy unicast replies),
// answers, and additionals.
// Returns: serialized DNS UDP payload bytes.
func EncodeResponse(id uint16, answers, additionals []ResourceRecord) ([]byte, error) {
	if len(answers)+len(additionals) > maxRecordCount {
		return nil, fmt.Errorf("%w: too many resource records", ErrMalformedPacket)
	}
	buf := make([]byte, dnsHeaderLen, 512)
	binary.BigEndian.PutUint16(buf[0:2], id)
	binary.BigEndian.PutUint16(buf[2:4], dnsFlagResponse)
	binary.BigEndian.PutUint16(buf[4:6], 0)
	binary.BigEndian.PutUint16(buf[6:8], uint16(len(answers)))
	binary.BigEndian.PutUint16(buf[8:10], 0)
	binary.BigEndian.PutUint16(buf[10:12], uint16(len(additionals)))

	for _, rr := range answers {
		var err error
		buf, err = appendResourceRecord(buf, rr)
		if err != nil {
			return nil, err
		}
	}
	for _, rr := range additionals {
		var err error
		buf, err = appendResourceRecord(buf, rr)
		if err != nil {
			return nil, err
		}
	}
	return buf, nil
}

// BuildAnnouncementRecords builds PTR, SRV, TXT and distinct A/AAAA records.
// Pass nil addresses for an instance-only goodbye.
func BuildAnnouncementRecords(ad Advertisement, ips []net.IP, ttl uint32) ([]ResourceRecord, error) {
	if ad.NodeID.IsZero() || (ttl > 0 && ad.Port == 0) {
		return nil, ErrInvalidAdvertisement
	}
	txt, err := BuildTXTRecords(ad)
	if err != nil {
		return nil, err
	}
	inst := FormatInstanceName(ad.Service, ad.NodeID)
	target := FormatTargetHost(ad.Service, ad.NodeID)

	recs := make([]ResourceRecord, 0, 3+len(ips))
	recs = append(recs,
		ResourceRecord{
			Name:   ServiceDomain,
			Type:   TypePTR,
			Class:  ClassIN,
			TTL:    ttl,
			Target: inst,
		},
		ResourceRecord{
			Name:       inst,
			Type:       TypeSRV,
			Class:      ClassCacheFlush,
			TTL:        ttl,
			Port:       ad.Port,
			Target:     target,
			CacheFlush: true,
		},
		ResourceRecord{
			Name:       inst,
			Type:       TypeTXT,
			Class:      ClassCacheFlush,
			TTL:        ttl,
			TXT:        txt,
			CacheFlush: true,
		},
	)
	seen := make(map[string]bool)
	for _, ip := range ips {
		if seen[ip.String()] || !validLANIP(ip, true) {
			continue
		}
		seen[ip.String()] = true
		rr := ResourceRecord{Name: target, Class: ClassCacheFlush, TTL: ttl, CacheFlush: true}
		if v4 := ip.To4(); v4 != nil {
			rr.Type = TypeA
			rr.IPv4 = append(net.IP(nil), v4...)
		} else {
			rr.Type = TypeAAAA
			rr.IPv6 = append(net.IP(nil), ip...)
		}
		recs = append(recs, rr)
	}
	return recs, nil
}

// DecodeMessage parses a raw DNS/mDNS UDP packet into a Message, safely supporting
// RFC 1035 name compression pointers with strict bounds and cycle protection.
func DecodeMessage(pkt []byte) (Message, error) {
	if len(pkt) < dnsHeaderLen {
		return Message{}, fmt.Errorf("%w: packet shorter than header", ErrMalformedPacket)
	}
	msg := Message{
		ID:    binary.BigEndian.Uint16(pkt[0:2]),
		Flags: binary.BigEndian.Uint16(pkt[2:4]),
	}
	qdCount := int(binary.BigEndian.Uint16(pkt[4:6]))
	anCount := int(binary.BigEndian.Uint16(pkt[6:8]))
	nsCount := int(binary.BigEndian.Uint16(pkt[8:10]))
	arCount := int(binary.BigEndian.Uint16(pkt[10:12]))
	if qdCount+anCount+nsCount+arCount > maxRecordCount {
		return Message{}, fmt.Errorf("%w: excessive record count", ErrMalformedPacket)
	}

	off := dnsHeaderLen
	if qdCount > 0 {
		msg.Questions = make([]Question, 0, qdCount)
	}
	for i := 0; i < qdCount; i++ {
		name, nextOff, err := decodeDNSName(pkt, off)
		if err != nil {
			return Message{}, err
		}
		if nextOff+4 > len(pkt) {
			return Message{}, fmt.Errorf("%w: truncated question", ErrMalformedPacket)
		}
		qtype := binary.BigEndian.Uint16(pkt[nextOff : nextOff+2])
		qclass := binary.BigEndian.Uint16(pkt[nextOff+2 : nextOff+4])
		off = nextOff + 4
		msg.Questions = append(msg.Questions, Question{
			Name:    name,
			Type:    qtype,
			Class:   qclass,
			Unicast: (qclass & 0x8000) != 0,
		})
	}

	readSection := func(count int) ([]ResourceRecord, error) {
		if count == 0 {
			return nil, nil
		}
		out := make([]ResourceRecord, 0, count)
		for i := 0; i < count; i++ {
			rr, nextOff, err := decodeResourceRecord(pkt, off)
			if err != nil {
				return nil, err
			}
			off = nextOff
			out = append(out, rr)
		}
		return out, nil
	}

	var err error
	if msg.Answers, err = readSection(anCount); err != nil {
		return Message{}, err
	}
	if msg.Authorities, err = readSection(nsCount); err != nil {
		return Message{}, err
	}
	if msg.Additionals, err = readSection(arCount); err != nil {
		return Message{}, err
	}
	return msg, nil
}

// appendResourceRecord encodes rr and appends it to dst.
func appendResourceRecord(dst []byte, rr ResourceRecord) ([]byte, error) {
	nameBytes, err := encodeDNSName(rr.Name)
	if err != nil {
		return nil, err
	}
	var rdata []byte
	switch rr.Type {
	case TypePTR:
		rdata, err = encodeDNSName(rr.Target)
		if err != nil {
			return nil, err
		}
	case TypeSRV:
		targetBytes, err := encodeDNSName(rr.Target)
		if err != nil {
			return nil, err
		}
		rdata = make([]byte, 6, 6+len(targetBytes))
		binary.BigEndian.PutUint16(rdata[0:2], rr.Priority)
		binary.BigEndian.PutUint16(rdata[2:4], rr.Weight)
		binary.BigEndian.PutUint16(rdata[4:6], rr.Port)
		rdata = append(rdata, targetBytes...)
	case TypeTXT:
		if len(rr.TXT) == 0 {
			rdata = []byte{0}
		} else {
			for _, s := range rr.TXT {
				if len(s) > 255 {
					return nil, fmt.Errorf("%w: TXT entry exceeds 255 bytes", ErrInvalidAdvertisement)
				}
				rdata = append(rdata, byte(len(s)))
				rdata = append(rdata, s...)
			}
		}
	case TypeAAAA:
		if rr.IPv6.To16() == nil || rr.IPv6.To4() != nil {
			return nil, fmt.Errorf("%w: invalid AAAA", ErrInvalidAdvertisement)
		}
		rdata = rr.IPv6
	case TypeA:
		v4 := rr.IPv4.To4()
		if v4 == nil {
			return nil, fmt.Errorf("%w: invalid IPv4 in A record", ErrInvalidAdvertisement)
		}
		rdata = make([]byte, 4)
		copy(rdata, v4)
	default:
		rdata = rr.RawRData
	}
	if len(rdata) > 0xffff {
		return nil, fmt.Errorf("%w: RDATA exceeds uint16", ErrMalformedPacket)
	}
	cls := rr.Class
	if cls == 0 {
		cls = ClassIN
	}
	if rr.CacheFlush {
		cls |= 0x8000
	}

	dst = append(dst, nameBytes...)
	dst = binary.BigEndian.AppendUint16(dst, rr.Type)
	dst = binary.BigEndian.AppendUint16(dst, cls)
	dst = binary.BigEndian.AppendUint32(dst, rr.TTL)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(rdata)))
	dst = append(dst, rdata...)
	return dst, nil
}

// decodeResourceRecord parses one resource record starting at off in pkt.
func decodeResourceRecord(pkt []byte, off int) (ResourceRecord, int, error) {
	name, nextOff, err := decodeDNSName(pkt, off)
	if err != nil {
		return ResourceRecord{}, 0, err
	}
	if nextOff+10 > len(pkt) {
		return ResourceRecord{}, 0, fmt.Errorf("%w: truncated RR header", ErrMalformedPacket)
	}
	rrType := binary.BigEndian.Uint16(pkt[nextOff : nextOff+2])
	rrClass := binary.BigEndian.Uint16(pkt[nextOff+2 : nextOff+4])
	ttl := binary.BigEndian.Uint32(pkt[nextOff+4 : nextOff+8])
	rdLen := int(binary.BigEndian.Uint16(pkt[nextOff+8 : nextOff+10]))
	rdataStart := nextOff + 10
	rdataEnd := rdataStart + rdLen
	if rdataEnd > len(pkt) {
		return ResourceRecord{}, 0, fmt.Errorf("%w: truncated RDATA", ErrMalformedPacket)
	}

	rr := ResourceRecord{
		Name:       name,
		Type:       rrType,
		Class:      rrClass,
		TTL:        ttl,
		CacheFlush: (rrClass & 0x8000) != 0,
	}
	baseClass := rrClass & 0x7fff
	if baseClass == ClassIN {
		switch rrType {
		case TypePTR:
			target, endOff, err := decodeDNSName(pkt, rdataStart)
			if err != nil || endOff != rdataEnd {
				return ResourceRecord{}, 0, fmt.Errorf("%w: invalid PTR RDATA", ErrMalformedPacket)
			}
			rr.Target = target
		case TypeSRV:
			if rdLen < 7 {
				return ResourceRecord{}, 0, fmt.Errorf("%w: short SRV RDATA", ErrMalformedPacket)
			}
			rr.Priority = binary.BigEndian.Uint16(pkt[rdataStart : rdataStart+2])
			rr.Weight = binary.BigEndian.Uint16(pkt[rdataStart+2 : rdataStart+4])
			rr.Port = binary.BigEndian.Uint16(pkt[rdataStart+4 : rdataStart+6])
			target, endOff, err := decodeDNSName(pkt, rdataStart+6)
			if err != nil || endOff != rdataEnd {
				return ResourceRecord{}, 0, fmt.Errorf("%w: invalid SRV target", ErrMalformedPacket)
			}
			rr.Target = target
		case TypeTXT:
			pos := rdataStart
			for pos < rdataEnd {
				segLen := int(pkt[pos])
				pos++
				if pos+segLen > rdataEnd {
					return ResourceRecord{}, 0, fmt.Errorf("%w: truncated TXT string", ErrMalformedPacket)
				}
				if segLen > 0 {
					rr.TXT = append(rr.TXT, string(pkt[pos:pos+segLen]))
				}
				pos += segLen
			}
		case TypeAAAA:
			if rdLen != 16 || net.IP(pkt[rdataStart:rdataEnd]).To4() != nil {
				return ResourceRecord{}, 0, fmt.Errorf("%w: invalid AAAA", ErrMalformedPacket)
			}
			rr.IPv6 = append(net.IP(nil), pkt[rdataStart:rdataEnd]...)
		case TypeA:
			if rdLen != 4 {
				return ResourceRecord{}, 0, fmt.Errorf("%w: invalid A record length %d", ErrMalformedPacket, rdLen)
			}
			ip := make(net.IP, 4)
			copy(ip, pkt[rdataStart:rdataEnd])
			rr.IPv4 = ip
		default:
			rr.RawRData = append([]byte(nil), pkt[rdataStart:rdataEnd]...)
		}
	} else {
		rr.RawRData = append([]byte(nil), pkt[rdataStart:rdataEnd]...)
	}
	return rr, rdataEnd, nil
}

// encodeDNSName encodes a DNS FQDN into RFC 1035 wire labels ending with 0x00.
func encodeDNSName(name string) ([]byte, error) {
	trimmed := strings.TrimSuffix(strings.TrimSpace(name), ".")
	if trimmed == "" {
		return []byte{0}, nil
	}
	labels := strings.Split(trimmed, ".")
	out := make([]byte, 0, len(trimmed)+2)
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > maxDNSLabelBytes {
			return nil, fmt.Errorf("%w: invalid DNS label %q", ErrMalformedPacket, lbl)
		}
		out = append(out, byte(len(lbl)))
		out = append(out, lbl...)
	}
	out = append(out, 0)
	if len(out) > maxDNSNameBytes {
		return nil, fmt.Errorf("%w: DNS name exceeds 255 bytes", ErrMalformedPacket)
	}
	return out, nil
}

// decodeDNSName decodes an RFC 1035 DNS name starting at off in pkt, following
// compression pointers with strict cycle and bounds guards.
func decodeDNSName(pkt []byte, off int) (string, int, error) {
	if off < 0 || off >= len(pkt) {
		return "", 0, fmt.Errorf("%w: offset out of range", ErrMalformedPacket)
	}
	var labels []string
	totalLen := 0
	cur := off
	nextOff := -1
	jumps := 0

	for {
		if cur >= len(pkt) {
			return "", 0, fmt.Errorf("%w: truncated DNS name", ErrMalformedPacket)
		}
		b := pkt[cur]
		if b == 0 {
			if nextOff < 0 {
				nextOff = cur + 1
			}
			break
		}
		switch b & 0xc0 {
		case 0xc0:
			if cur+1 >= len(pkt) {
				return "", 0, fmt.Errorf("%w: truncated compression pointer", ErrMalformedPacket)
			}
			ptr := int(b&0x3f)<<8 | int(pkt[cur+1])
			if ptr >= len(pkt) || ptr == cur {
				return "", 0, fmt.Errorf("%w: invalid compression pointer", ErrMalformedPacket)
			}
			if nextOff < 0 {
				nextOff = cur + 2
			}
			jumps++
			if jumps > maxPointerJumps {
				return "", 0, fmt.Errorf("%w: compression pointer cycle", ErrMalformedPacket)
			}
			cur = ptr
		case 0x00:
			segLen := int(b)
			if segLen > maxDNSLabelBytes || cur+1+segLen > len(pkt) {
				return "", 0, fmt.Errorf("%w: invalid label length", ErrMalformedPacket)
			}
			lbl := string(pkt[cur+1 : cur+1+segLen])
			totalLen += segLen + 1
			if totalLen > maxDNSNameBytes {
				return "", 0, fmt.Errorf("%w: DNS name too long", ErrMalformedPacket)
			}
			labels = append(labels, lbl)
			cur += 1 + segLen
		default:
			return "", 0, fmt.Errorf("%w: reserved DNS label bits", ErrMalformedPacket)
		}
	}
	if len(labels) == 0 {
		return ".", nextOff, nil
	}
	return strings.Join(labels, ".") + ".", nextOff, nil
}

// normalizeDNSName lowercases a DNS name and ensures a trailing dot.
func normalizeDNSName(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return ""
	}
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// isValidMetaKey reports whether k is a non-empty <= 32-char safe metadata key.
func isValidMetaKey(k string) bool {
	if k == "" || len(k) > maxMetaKeyLen {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// isControlRune reports whether r is a Unicode control character.
func isControlRune(r rune) bool {
	return r < 0x20 || r == 0x7f || unicode.IsControl(r)
}

// containsControlChar reports whether s contains any control character.
func containsControlChar(s string) bool {
	for _, r := range s {
		if isControlRune(r) {
			return true
		}
	}
	return false
}
