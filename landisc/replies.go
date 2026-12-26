package landisc

import (
	"encoding/binary"
	"net"
	"slices"
)

// asksFor checks a question's name, class and requested record type.
func asksFor(q Question, name string, kind uint16) bool {
	return q.Class&0x7fff == ClassIN && (q.Type == kind || q.Type == TypeANY) && normalizeDNSName(q.Name) == name
}

// matchesQuestion skips unrelated traffic before constructing response records.
func matchesQuestion(m Message, ad Advertisement) bool {
	inst, host := FormatInstanceName(ad.Service, ad.NodeID), FormatTargetHost(ad.Service, ad.NodeID)
	for _, q := range m.Questions {
		if asksFor(q, ServiceDomain, TypePTR) || asksFor(q, DNSSDMetaQueryDomain, TypePTR) || asksFor(q, inst, TypeSRV) || asksFor(q, inst, TypeTXT) || asksFor(q, host, TypeA) || asksFor(q, host, TypeAAAA) {
			return true
		}
	}
	return false
}

// conflicts detects competing unique service data while ignoring reflected announcements.
func conflicts(m Message, ad Advertisement) bool {
	inst := FormatInstanceName(ad.Service, ad.NodeID)
	for _, rr := range m.AllRecords() {
		if rr.TTL == 0 || rr.Class&0x7fff != ClassIN || normalizeDNSName(rr.Name) != inst {
			continue
		}
		if rr.Type == TypeSRV && (rr.Port != ad.Port || normalizeDNSName(rr.Target) != FormatTargetHost(ad.Service, ad.NodeID)) {
			return true
		}
		if rr.Type == TypeTXT {
			txt, _ := BuildTXTRecords(ad)
			if !slices.Equal(txt, rr.TXT) {
				return true
			}
		}
	}
	return false
}

// knownAnswer applies RFC 6762 section 7.1 to exact RDATA matches.
func knownAnswer(rr ResourceRecord, known []ResourceRecord) bool {
	for _, k := range known {
		if k.Class&0x7fff != ClassIN || k.Type != rr.Type || normalizeDNSName(k.Name) != rr.Name || k.TTL < rr.TTL/2 {
			continue
		}
		switch rr.Type {
		case TypePTR:
			if normalizeDNSName(k.Target) == rr.Target {
				return true
			}
		case TypeSRV:
			if k.Priority == rr.Priority && k.Weight == rr.Weight && k.Port == rr.Port && normalizeDNSName(k.Target) == rr.Target {
				return true
			}
		case TypeTXT:
			if slices.Equal(k.TXT, rr.TXT) {
				return true
			}
		case TypeA:
			if rr.IPv4.Equal(k.IPv4) {
				return true
			}
		case TypeAAAA:
			if rr.IPv6.Equal(k.IPv6) {
				return true
			}
		}
	}
	return false
}

// replyRecords selects one reply destination for the remaining questions.
func replyRecords(m Message, ad Advertisement, ips []net.IP, legacy bool) (answers, extras []ResourceRecord, unicast bool) {
	records, err := BuildAnnouncementRecords(ad, ips, DefaultTTLSeconds)
	if err != nil {
		return nil, nil, false
	}
	records = append(records, ResourceRecord{Name: DNSSDMetaQueryDomain, Class: ClassIN, Type: TypePTR, Target: ServiceDomain, TTL: DefaultTTLSeconds})
	unicast = true
	var full, addresses bool
	for _, rr := range records {
		if !legacy && knownAnswer(rr, m.Answers) {
			continue
		}
		matched := false
		for _, q := range m.Questions {
			if asksFor(q, rr.Name, rr.Type) {
				matched = true
				if !legacy && !q.Unicast {
					unicast = false
				}
			}
		}
		if matched {
			answers = append(answers, rr)
			if rr.Name == ServiceDomain {
				full = true
			}
			if rr.Type == TypeSRV {
				addresses = true
			}
		} else if full && (rr.Type == TypeSRV || rr.Type == TypeTXT) || (full || addresses) && (rr.Type == TypeA || rr.Type == TypeAAAA) {
			extras = append(extras, rr)
		}
	}
	return
}

// encodeReply echoes legacy questions and ID without leaking cache-flush flags.
func encodeReply(m Message, answers, extra []ResourceRecord, legacy bool) ([]byte, error) {
	if !legacy {
		return EncodeResponse(0, answers, extra)
	}
	for _, section := range [][]ResourceRecord{answers, extra} {
		for i := range section {
			section[i].Class = ClassIN
			section[i].CacheFlush = false
			section[i].TTL = min(section[i].TTL, 10)
		}
	}
	pkt, err := EncodeResponse(m.ID, answers, extra)
	if err != nil {
		return nil, err
	}
	result := append([]byte(nil), pkt[:dnsHeaderLen]...)
	binary.BigEndian.PutUint16(result[4:6], uint16(len(m.Questions)))
	for _, q := range m.Questions {
		name, err := encodeDNSName(q.Name)
		if err != nil {
			return nil, err
		}
		result = append(result, name...)
		result = binary.BigEndian.AppendUint16(result, q.Type)
		result = binary.BigEndian.AppendUint16(result, q.Class)
	}
	return append(result, pkt[dnsHeaderLen:]...), nil
}
