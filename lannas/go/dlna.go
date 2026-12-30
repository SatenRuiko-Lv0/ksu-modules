package main

import (
	"context"
	"crypto/sha1"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

type DLNAServer struct {
	app  *App
	udn  string
}

func NewDLNAServer(app *App) *DLNAServer {
	h := sha1.Sum([]byte("lannas-oneplus-dlna-v1"))
	udn := fmt.Sprintf("uuid:%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
	return &DLNAServer{app: app, udn: udn}
}

func listLANIPv4Interfaces() []struct {
	iface net.Interface
	ip    net.IP
} {
	var res []struct {
		iface net.Interface
		ip    net.IP
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return res
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		// Skip cellular WAN / VPN TUN interfaces
		n := ifc.Name
		if strings.HasPrefix(n, "rmnet") || strings.HasPrefix(n, "ccmni") || n == "meta" || strings.HasPrefix(n, "tun") || strings.HasPrefix(n, "dummy") {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 != nil && (ip4[0] == 192 && ip4[1] == 168 || ip4[0] == 10 || (ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31)) {
				res = append(res, struct {
					iface net.Interface
					ip    net.IP
				}{iface: ifc, ip: ip4})
				break
			}
		}
	}
	return res
}

func (d *DLNAServer) RunSSDP(ctx context.Context) {
	cfg := d.app.GetConfig()
	if !cfg.DLNAEnabled {
		return
	}

	group := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	bound := make(map[string]*net.UDPConn)

	syncListeners := func() {
		active := make(map[string]bool)
		for _, li := range listLANIPv4Interfaces() {
			key := li.iface.Name + ":" + li.ip.String()
			active[key] = true
			if _, ok := bound[key]; ok {
				continue
			}
			ifc := li.iface
			if c, err := net.ListenMulticastUDP("udp4", &ifc, group); err == nil {
				bound[key] = c
				go d.serveSSDPConn(ctx, c, li.ip)
			}
		}
		for k, c := range bound {
			if !active[k] && k != "wildcard" {
				_ = c.Close()
				delete(bound, k)
			}
		}
		if len(bound) == 0 {
			if c, err := net.ListenMulticastUDP("udp4", nil, group); err == nil {
				bound["wildcard"] = c
				go d.serveSSDPConn(ctx, c, nil)
			}
		}
	}

	syncListeners()
	logf("INFO", "DLNA SSDP MediaServer active (%d LAN interfaces, share=%s)", len(bound), cfg.DLNAShare)
	go d.announceLoop(ctx, group)

	// Re-sync multicast listeners every 30s so hot-plugged USB Ethernet (eth0) or toggled hotspot joins automatically
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, c := range bound {
				_ = c.Close()
			}
			return
		case <-tick.C:
			syncListeners()
		}
	}
}

func (d *DLNAServer) announceLoop(ctx context.Context, group *net.UDPAddr) {
	sendAll := func() {
		cfg := d.app.GetConfig()
		if !cfg.DLNAEnabled {
			return
		}
		sts := []string{
			"upnp:rootdevice",
			d.udn,
			"urn:schemas-upnp-org:device:MediaServer:1",
			"urn:schemas-upnp-org:service:ContentDirectory:1",
		}
		for _, li := range listLANIPv4Interfaces() {
			uc, err := net.DialUDP("udp4", &net.UDPAddr{IP: li.ip, Port: 0}, group)
			if err != nil {
				continue
			}
			loc := fmt.Sprintf("http://%s:%d/dlna/device.xml", li.ip.String(), cfg.HTTPPort)
			for _, st := range sts {
				usn := d.udn + "::" + st
				if st == d.udn {
					usn = d.udn
				}
				pkt := fmt.Sprintf("NOTIFY * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nCACHE-CONTROL: max-age=1800\r\nLOCATION: %s\r\nNT: %s\r\nNTS: ssdp:alive\r\nSERVER: Linux/Android UPnP/1.0 LanNAS/1.0\r\nUSN: %s\r\n\r\n",
					loc, st, usn)
				_, _ = uc.Write([]byte(pkt))
			}
			_ = uc.Close()
		}
	}

	sendAll()
	tick := time.NewTicker(60 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			sendAll()
		}
	}
}

func (d *DLNAServer) pickLocalIPFor(peer net.IP) string {
	lanIfs := listLANIPv4Interfaces()
	if peer4 := peer.To4(); peer4 != nil {
		for _, li := range lanIfs {
			// Match same /24 subnet first (e.g. 192.168.43.x -> 192.168.43.1, 192.168.45.x -> 192.168.45.1)
			if li.ip[0] == peer4[0] && li.ip[1] == peer4[1] && li.ip[2] == peer4[2] {
				return li.ip.String()
			}
		}
	}
	if len(lanIfs) > 0 {
		return lanIfs[0].ip.String()
	}
	return "192.168.43.1"
}

func (d *DLNAServer) serveSSDPConn(ctx context.Context, conn *net.UDPConn, fixedIP net.IP) {
	buf := make([]byte, 2048)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		if !IsLANAddr(src.String()) {
			continue
		}
		msg := string(buf[:n])
		if !strings.HasPrefix(msg, "M-SEARCH") {
			continue
		}
		st := ""
		for _, line := range strings.Split(msg, "\r\n") {
			if len(line) > 3 && strings.EqualFold(line[:3], "ST:") {
				st = strings.TrimSpace(line[3:])
				break
			}
		}
		if st == "" {
			continue
		}
		match := st == "ssdp:all" || st == "upnp:rootdevice" || st == d.udn ||
			st == "urn:schemas-upnp-org:device:MediaServer:1" ||
			st == "urn:schemas-upnp-org:service:ContentDirectory:1"
		if !match {
			continue
		}
		localIP := ""
		if fixedIP != nil {
			localIP = fixedIP.String()
		} else {
			localIP = d.pickLocalIPFor(src.IP)
		}
		cfg := d.app.GetConfig()
		loc := fmt.Sprintf("http://%s:%d/dlna/device.xml", localIP, cfg.HTTPPort)
		respST := st
		if respST == "ssdp:all" {
			respST = "urn:schemas-upnp-org:device:MediaServer:1"
		}
		usn := d.udn + "::" + respST
		if respST == d.udn {
			usn = d.udn
		}
		reply := fmt.Sprintf("HTTP/1.1 200 OK\r\nCACHE-CONTROL: max-age=1800\r\nDATE: %s\r\nEXT:\r\nLOCATION: %s\r\nSERVER: Linux/Android UPnP/1.0 LanNAS/1.0\r\nST: %s\r\nUSN: %s\r\n\r\n",
			time.Now().UTC().Format(http.TimeFormat), loc, respST, usn)
		if uc, derr := net.DialUDP("udp4", nil, src); derr == nil {
			_, _ = uc.Write([]byte(reply))
			_ = uc.Close()
		}
	}
}

func (d *DLNAServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cfg := d.app.GetConfig()
	switch {
	case r.URL.Path == "/dlna/device.xml":
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		var nameEsc strings.Builder
		_ = xml.EscapeText(&nameEsc, []byte(cfg.DLNAName))
		fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
  <specVersion><major>1</major><minor>0</minor></specVersion>
  <device>
    <deviceType>urn:schemas-upnp-org:device:MediaServer:1</deviceType>
    <friendlyName>%s</friendlyName>
    <manufacturer>LanNAS</manufacturer>
    <modelName>LanNAS MediaServer</modelName>
    <UDN>%s</UDN>
    <serviceList>
      <service>
        <serviceType>urn:schemas-upnp-org:service:ContentDirectory:1</serviceType>
        <serviceId>urn:upnp-org:serviceId:ContentDirectory</serviceId>
        <SCPDURL>/dlna/cds.xml</SCPDURL>
        <controlURL>/dlna/control</controlURL>
        <eventSubURL>/dlna/event</eventSubURL>
      </service>
      <service>
        <serviceType>urn:schemas-upnp-org:service:ConnectionManager:1</serviceType>
        <serviceId>urn:upnp-org:serviceId:ConnectionManager</serviceId>
        <SCPDURL>/dlna/cms.xml</SCPDURL>
        <controlURL>/dlna/cms_control</controlURL>
        <eventSubURL>/dlna/event</eventSubURL>
      </service>
    </serviceList>
  </device>
</root>`, nameEsc.String(), d.udn)

	case r.URL.Path == "/dlna/cds.xml":
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = io.WriteString(w, dlnaCDSXML)

	case r.URL.Path == "/dlna/cms.xml":
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = io.WriteString(w, dlnaCMSXML)

	case r.URL.Path == "/dlna/control":
		d.handleSOAPBrowse(w, r)

	case r.URL.Path == "/dlna/cms_control":
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:GetProtocolInfoResponse xmlns:u="urn:schemas-upnp-org:service:ConnectionManager:1"><Source>http-get:*:video/mp4:*,http-get:*:video/x-matroska:*,http-get:*:video/webm:*,http-get:*:video/quicktime:*,http-get:*:video/mp2t:*,http-get:*:audio/mpeg:*,http-get:*:audio/flac:*,http-get:*:image/jpeg:*,http-get:*:image/png:*</Source><Sink></Sink></u:GetProtocolInfoResponse></s:Body></s:Envelope>`)

	case strings.HasPrefix(r.URL.Path, "/dlna/media/"):
		// Strictly confine DLNA media streaming to cfg.DLNAShare (e.g. "内网云盘") ONLY!
		rel := strings.TrimPrefix(r.URL.Path, "/dlna/media")
		vpath := cleanVPath("/" + cfg.DLNAShare + "/" + strings.TrimPrefix(rel, "/"))
		if !strings.HasPrefix(vpath, "/"+cfg.DLNAShare+"/") {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		realPath, _, isRoot, err := d.app.vfs.Resolve(vpath)
		if err != nil || isRoot {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(realPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || fi.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", guessMime(fi.Name(), false))
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("transferMode.dlna.org", "Streaming")
		w.Header().Set("contentFeatures.dlna.org", "DLNA.ORG_OP=01;DLNA.ORG_CI=0")
		http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)

	default:
		w.WriteHeader(http.StatusOK)
	}
}

func xmlTagValue(body, tag string) string {
	open := "<" + tag + ">"
	closeT := "</" + tag + ">"
	i := strings.Index(body, open)
	if i < 0 {
		return ""
	}
	i += len(open)
	j := strings.Index(body[i:], closeT)
	if j < 0 {
		return ""
	}
	return strings.TrimSpace(body[i : i+j])
}

func (d *DLNAServer) handleSOAPBrowse(w http.ResponseWriter, r *http.Request) {
	cfg := d.app.GetConfig()
	rawBody, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	body := string(rawBody)

	objID := xmlTagValue(body, "ObjectID")
	if objID == "" {
		objID = "0"
	}
	browseFlag := xmlTagValue(body, "BrowseFlag")
	startIdx, _ := strconv.Atoi(xmlTagValue(body, "StartingIndex"))
	reqCount, _ := strconv.Atoi(xmlTagValue(body, "RequestedCount"))
	if startIdx < 0 {
		startIdx = 0
	}

	media := d.app.vfs.ScanMediaFiles(cfg.DLNAShare, true)

	var didl strings.Builder
	didl.WriteString(`<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/">`)

	total := len(media)
	returned := 0

	if browseFlag == "BrowseMetadata" && objID == "0" {
		fmt.Fprintf(&didl, `<container id="0" parentID="-1" restricted="1" childCount="%d"><dc:title>`, total)
		_ = xml.EscapeText(&didl, []byte(cfg.DLNAName))
		didl.WriteString(`</dc:title><upnp:class>object.container.storageFolder</upnp:class></container>`)
		total, returned = 1, 1
	} else {
		end := total
		if reqCount > 0 && startIdx+reqCount < end {
			end = startIdx + reqCount
		}
		if startIdx > total {
			startIdx = total
		}
		prefix := "/" + cfg.DLNAShare + "/"
		for idx := startIdx; idx < end; idx++ {
			m := media[idx]
			rel := strings.TrimPrefix(m.VPath, prefix)
			parts := strings.Split(rel, "/")
			for i, p := range parts {
				parts[i] = url.PathEscape(p)
			}
			mediaURL := fmt.Sprintf("http://%s/dlna/media/%s", r.Host, strings.Join(parts, "/"))
			kind, _ := isMediaFile(m.Name)
			upnpClass := "object.item.videoItem"
			if kind == "audio" {
				upnpClass = "object.item.audioItem.musicTrack"
			} else if kind == "image" {
				upnpClass = "object.item.imageItem.photo"
			}
			fmt.Fprintf(&didl, `<item id="item-%d" parentID="0" restricted="1"><dc:title>`, idx+1)
			_ = xml.EscapeText(&didl, []byte(strings.TrimSuffix(m.Name, path.Ext(m.Name))))
			didl.WriteString(`</dc:title><upnp:class>` + upnpClass + `</upnp:class>`)
			fmt.Fprintf(&didl, `<res size="%d" protocolInfo="http-get:*:%s:DLNA.ORG_OP=01;DLNA.ORG_CI=0">`, m.Size, m.Mime)
			_ = xml.EscapeText(&didl, []byte(mediaURL))
			didl.WriteString(`</res></item>`)
			returned++
		}
	}
	didl.WriteString(`</DIDL-Lite>`)

	var escapedDIDL strings.Builder
	_ = xml.EscapeText(&escapedDIDL, []byte(didl.String()))

	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><Result>%s</Result><NumberReturned>%d</NumberReturned><TotalMatches>%d</TotalMatches><UpdateID>1</UpdateID></u:BrowseResponse></s:Body></s:Envelope>`,
		escapedDIDL.String(), returned, total)
}

const dlnaCDSXML = `<?xml version="1.0" encoding="utf-8"?>
<scpd xmlns="urn:schemas-upnp-org:service-1-0">
  <specVersion><major>1</major><minor>0</minor></specVersion>
  <actionList>
    <action>
      <name>Browse</name>
      <argumentList>
        <argument><name>ObjectID</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_ObjectID</relatedStateVariable></argument>
        <argument><name>BrowseFlag</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_BrowseFlag</relatedStateVariable></argument>
        <argument><name>Filter</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_Filter</relatedStateVariable></argument>
        <argument><name>StartingIndex</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_Index</relatedStateVariable></argument>
        <argument><name>RequestedCount</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_Count</relatedStateVariable></argument>
        <argument><name>SortCriteria</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_SortCriteria</relatedStateVariable></argument>
        <argument><name>Result</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Result</relatedStateVariable></argument>
        <argument><name>NumberReturned</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Count</relatedStateVariable></argument>
        <argument><name>TotalMatches</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Count</relatedStateVariable></argument>
        <argument><name>UpdateID</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_UpdateID</relatedStateVariable></argument>
      </argumentList>
    </action>
  </actionList>
  <serviceStateTable>
    <stateVariable sendEvents="no"><name>A_ARG_TYPE_ObjectID</name><dataType>string</dataType></stateVariable>
    <stateVariable sendEvents="no"><name>A_ARG_TYPE_Result</name><dataType>string</dataType></stateVariable>
    <stateVariable sendEvents="no"><name>A_ARG_TYPE_BrowseFlag</name><dataType>string</dataType></stateVariable>
    <stateVariable sendEvents="no"><name>A_ARG_TYPE_Filter</name><dataType>string</dataType></stateVariable>
    <stateVariable sendEvents="no"><name>A_ARG_TYPE_SortCriteria</name><dataType>string</dataType></stateVariable>
    <stateVariable sendEvents="no"><name>A_ARG_TYPE_Index</name><dataType>ui4</dataType></stateVariable>
    <stateVariable sendEvents="no"><name>A_ARG_TYPE_Count</name><dataType>ui4</dataType></stateVariable>
    <stateVariable sendEvents="no"><name>A_ARG_TYPE_UpdateID</name><dataType>ui4</dataType></stateVariable>
  </serviceStateTable>
</scpd>`

const dlnaCMSXML = `<?xml version="1.0" encoding="utf-8"?>
<scpd xmlns="urn:schemas-upnp-org:service-1-0">
  <specVersion><major>1</major><minor>0</minor></specVersion>
  <actionList>
    <action>
      <name>GetProtocolInfo</name>
      <argumentList>
        <argument><name>Source</name><direction>out</direction><relatedStateVariable>SourceProtocolInfo</relatedStateVariable></argument>
        <argument><name>Sink</name><direction>out</direction><relatedStateVariable>SinkProtocolInfo</relatedStateVariable></argument>
      </argumentList>
    </action>
  </actionList>
  <serviceStateTable>
    <stateVariable sendEvents="yes"><name>SourceProtocolInfo</name><dataType>string</dataType></stateVariable>
    <stateVariable sendEvents="yes"><name>SinkProtocolInfo</name><dataType>string</dataType></stateVariable>
  </serviceStateTable>
</scpd>`
