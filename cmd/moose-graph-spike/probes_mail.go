//go:build spike

package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const epochFilter = "receivedDateTime ge 1900-01-01T00:00:00Z"

func stamp() string { return time.Now().UTC().Format("20060102T150405Z") }

// folderID resolves a well-known folder name, cached for the run.
func (s *spike) folderID(name string) string {
	if id, ok := s.folders[name]; ok {
		return id
	}
	g := s.call("GET", q("/me/mailFolders/"+name, "$select", "id"), nil)
	id := gs(g.JSON, "id")
	if g.ok() {
		s.folders[name] = id
	}
	return id
}

// createDraft posts a draft and registers its permanent delete. The subject
// always starts with the spike marker.
func (s *spike) createDraft(fields map[string]any) gresp {
	if _, ok := fields["subject"]; !ok {
		fields["subject"] = spikeMarker + " draft " + stamp()
	}
	g := s.call("POST", "/me/messages", fields)
	if id := gs(g.JSON, "id"); g.ok() && id != "" {
		s.later(func() { s.discardMessage(id) })
	}
	return g
}

// discardMessage permanently deletes a message; a 404 means it is already gone.
func (s *spike) discardMessage(id string) {
	g := s.call("POST", "/me/messages/"+id+"/permanentDelete", nil)
	if !g.ok() && g.Status != 404 {
		s.call("DELETE", "/me/messages/"+id, nil)
	}
}

func probeWellKnownFolders(s *spike) (string, string) {
	names := []string{"inbox", "sentitems", "drafts", "deleteditems", "junkemail", "archive"}
	got := map[string]string{}
	for _, n := range names {
		g := s.call("GET", q("/me/mailFolders/"+n, "$select", "id,displayName,parentFolderId"), nil)
		got[n] = g.summary()
		if g.ok() {
			s.folders[n] = gs(g.JSON, "id")
		}
	}
	// Does v1.0 expose wellKnownName? Record either way.
	w := s.call("GET", q("/me/mailFolders/inbox", "$select", "id,wellKnownName"), nil)
	s.note("results", got)
	s.note("wellKnownName_select", w.summary())
	required := []string{"inbox", "sentitems", "drafts", "deleteditems", "junkemail"}
	ok := true
	for _, n := range required {
		ok = ok && s.folders[n] != ""
	}
	return verdict(ok), fmt.Sprintf("%v; $select=wellKnownName on v1.0: %s", got, w.summary())
}

func probeImmutableID(s *spike) (string, string) {
	d := s.createDraft(map[string]any{"subject": spikeMarker + " immutable-id " + stamp(), "body": map[string]any{"contentType": "text", "content": "moose spike"}})
	if !d.ok() {
		return statusFail, "create draft: " + d.summary()
	}
	id := gs(d.JSON, "id")
	m := s.call("POST", "/me/messages/"+id+"/move", map[string]any{"destinationId": "deleteditems"})
	movedID := gs(m.JSON, "id")
	after := s.call("GET", q("/me/messages/"+id, "$select", "id,parentFolderId"), nil)
	trash := s.folderID("deleteditems")
	// The same draft read without the header, to show the id formats differ.
	plain := s.call("GET", q("/me/messages/"+id, "$select", "id"), nil, withoutImmutable())
	same := movedID == id
	inTrash := gs(after.JSON, "parentFolderId") == trash && trash != ""
	s.note("move_status", m.summary())
	s.note("id_unchanged_by_move", same)
	s.note("get_by_original_id", after.summary())
	s.note("parent_is_deleteditems", inTrash)
	s.note("id_without_prefer_differs", gs(plain.JSON, "id") != id)
	return verdict(m.ok() && same && after.ok() && inTrash), fmt.Sprintf(
		"move %s; id unchanged=%v; GET by original id %s, in deleteditems=%v; id without Prefer differs=%v",
		m.summary(), same, after.summary(), inTrash, gs(plain.JSON, "id") != id)
}

// probeSearchImmutableID compares the id of each $search hit, as returned and
// after translateExchangeIds, with the id a $filter gives the same message.
func probeSearchImmutableID(s *spike) (string, string) {
	g := s.call("GET", q("/me/messages", "$search", `"moose"`, "$top", "5", "$select", "id,internetMessageId"), nil)
	hits := arr(g.JSON, "value")
	if !g.ok() || len(hits) == 0 {
		return statusInfo, fmt.Sprintf("$search %s, %d hits; put a message with the word moose in the mailbox and rerun", g.summary(), len(hits))
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = gs(h, "id")
	}
	tr := s.call("POST", "/me/translateExchangeIds", map[string]any{"inputIds": ids, "sourceIdType": "restId", "targetIdType": "restImmutableEntryId"})
	target := map[string]string{}
	for _, v := range arr(tr.JSON, "value") {
		target[gs(v, "sourceId")] = gs(v, "targetId")
	}
	same, translated := 0, 0
	for i, h := range hits {
		f := s.call("GET", q("/me/messages", "$filter", "internetMessageId eq '"+strings.ReplaceAll(gs(h, "internetMessageId"), "'", "''")+"'", "$select", "id"), nil)
		for _, m := range arr(f.JSON, "value") {
			if gs(m, "id") == ids[i] {
				same++
			}
			if t := target[ids[i]]; t != "" && gs(m, "id") == t {
				translated++
			}
		}
	}
	return verdict(tr.ok() && translated == len(hits)), fmt.Sprintf(
		"%d $search hits; ids already immutable: %d; translate %s; translated ids equal to the $filter ids: %d",
		len(hits), same, tr.summary(), translated)
}

func probeSearchFilter(s *spike) (string, string) {
	both := s.call("GET", q("/me/messages", "$search", `"moose"`, "$filter", "isRead eq false", "$top", "5", "$select", "id"), nil)
	searchOnly := s.call("GET", q("/me/messages", "$search", `"moose"`, "$top", "5", "$select", "id"), nil)
	filterOnly := s.call("GET", q("/me/messages", "$filter", epochFilter+" and isRead eq false", "$orderby", "receivedDateTime desc", "$top", "5", "$select", "id"), nil)
	kqlUnread := s.call("GET", q("/me/messages", "$search", `"isread:false moose"`, "$top", "5", "$select", "id"), nil)
	s.note("search_plus_filter", both.summary())
	s.note("search_plus_filter_error", gs(both.JSON, "error", "message"))
	s.note("search_only", searchOnly.summary())
	s.note("filter_only", filterOnly.summary())
	s.note("kql_isread_in_search", kqlUnread.summary())
	return verdict(!both.ok() && searchOnly.ok() && filterOnly.ok()), fmt.Sprintf(
		"$search+$filter %s; $search alone %s; $filter alone %s; KQL isread:false inside $search %s",
		both.summary(), searchOnly.summary(), filterOnly.summary(), kqlUnread.summary())
}

func probeInefficientFilter(s *spike) (string, string) {
	bare := s.call("GET", q("/me/messages", "$filter", "isRead eq false", "$orderby", "receivedDateTime desc", "$top", "5", "$select", "id"), nil)
	led := s.call("GET", q("/me/messages", "$filter", epochFilter+" and isRead eq false", "$orderby", "receivedDateTime desc", "$top", "5", "$select", "id"), nil)
	latest := s.call("GET", q("/me/messages", "$orderby", "receivedDateTime desc", "$top", "1", "$select", "id,conversationId"), nil)
	conv := gs(firstOf(latest.JSON), "conversationId")
	var convOrdered, convPlain gresp
	if conv != "" {
		f := "conversationId eq '" + strings.ReplaceAll(conv, "'", "''") + "'"
		convOrdered = s.call("GET", q("/me/messages", "$filter", f, "$orderby", "receivedDateTime desc", "$select", "id"), nil)
		convPlain = s.call("GET", q("/me/messages", "$filter", f, "$select", "id,receivedDateTime"), nil)
	}
	s.note("isread_with_orderby", bare.summary())
	s.note("receiveddatetime_first", led.summary())
	s.note("conversation_with_orderby", convOrdered.summary())
	s.note("conversation_plain", convPlain.summary())
	return verdict(led.ok() && (conv == "" || convPlain.ok())), fmt.Sprintf(
		"isRead+$orderby %s; receivedDateTime-first %s; conversationId+$orderby %s; conversationId alone %s",
		bare.summary(), led.summary(), convOrdered.summary(), convPlain.summary())
}

func firstOf(m map[string]any) any {
	if v := arr(m, "value"); len(v) > 0 {
		return v[0]
	}
	return nil
}

func probeKQLQuoting(s *spike) (string, string) {
	cases := []string{
		`"\"moose spike\""`,
		`"subject:\"moose spike\""`,
		`"received>=2024-01-01 moose"`,
		`"hasattachments:true"`,
		`"from:example.com"`,
	}
	var parts []string
	ok := true
	for _, c := range cases {
		g := s.call("GET", q("/me/messages", "$search", c, "$top", "3", "$select", "id"), nil)
		parts = append(parts, fmt.Sprintf("%s -> %s (%d hits)", c, g.summary(), len(arr(g.JSON, "value"))))
		ok = ok && g.ok()
	}
	s.note("cases", parts)
	return verdict(ok), strings.Join(parts, "; ")
}

func probePaging(s *spike) (string, string) {
	f := s.call("GET", q("/me/messages", "$filter", epochFilter, "$orderby", "receivedDateTime desc", "$top", "2", "$select", "id"), nil)
	sr := s.call("GET", q("/me/messages", "$search", `"the"`, "$top", "2", "$select", "id"), nil)
	fl, sl := gs(f.JSON, "@odata.nextLink"), gs(sr.JSON, "@odata.nextLink")
	fp, sp := nextLinkParams(fl), nextLinkParams(sl)
	var f2, s2 gresp
	if fl != "" {
		f2 = s.call("GET", fl, nil)
	}
	if sl != "" {
		s2 = s.call("GET", sl, nil)
	}
	s.note("filter_nextlink_params", fp)
	s.note("search_nextlink_params", sp)
	s.note("filter_page2", f2.summary())
	s.note("search_page2", s2.summary())
	ok := slices.Contains(fp, "$skip") && (sl == "" || slices.Contains(sp, "$skiptoken"))
	return verdict(ok), fmt.Sprintf("$filter nextLink params %v (page 2 %s); $search nextLink params %v (page 2 %s)",
		fp, f2.summary(), sp, s2.summary())
}

func probeMessageReferences(s *spike) (string, string) {
	list := s.call("GET", q("/me/mailFolders/inbox/messages", "$filter", epochFilter, "$orderby", "receivedDateTime desc", "$top", "50", "$select", "id,subject"), nil)
	var id string
	for _, v := range arr(list.JSON, "value") {
		sub := strings.ToLower(gs(v, "subject"))
		if strings.HasPrefix(sub, "re:") || strings.HasPrefix(sub, "re ") {
			id = gs(v, "id")
			break
		}
	}
	if id == "" {
		return statusInfo, "no reply (Re:) message among the latest 50 inbox messages; reply to the attendee thread and rerun"
	}
	g := s.call("GET", q("/me/messages/"+id, "$select", "internetMessageHeaders,internetMessageId"), nil)
	// Keep header names only; values of Received lines and the like carry hosts and IPs.
	var names []string
	refs := map[string]string{}
	for _, h := range arr(g.JSON, "internetMessageHeaders") {
		n := gs(h, "name")
		names = append(names, n)
		if msgIDHeaders[strings.ToLower(n)] {
			refs[n] = gs(h, "value")
		}
	}
	s.rec[len(s.rec)-1].RespBody = map[string]any{"header_names": names, "threading_headers": refs}
	s.note("header_names", names)
	_, hasRefs := refs["References"]
	_, hasIRT := refs["In-Reply-To"]
	return verdict(g.ok() && hasRefs), fmt.Sprintf("%s; %d headers; References present=%v, In-Reply-To present=%v",
		g.summary(), len(names), hasRefs, hasIRT)
}

func probeAttachmentValue(s *spike) (string, string) {
	list := s.call("GET", q("/me/messages", "$filter", epochFilter+" and hasAttachments eq true", "$orderby", "receivedDateTime desc", "$top", "15", "$select", "id"), nil)
	var refNote string
	for _, m := range arr(list.JSON, "value") {
		mid := gs(m, "id")
		atts := s.call("GET", q("/me/messages/"+mid+"/attachments", "$select", "id,contentType,size,isInline"), nil)
		for _, a := range arr(atts.JSON, "value") {
			kind := gs(a, "@odata.type")
			aid := gs(a, "id")
			switch kind {
			case "#microsoft.graph.fileAttachment":
				v := s.call("GET", "/me/messages/"+mid+"/attachments/"+aid+"/$value", nil)
				size := intOf(get(a, "size"), -1)
				s.note("attachment_type", kind)
				s.note("declared_size", size)
				s.note("value_bytes", len(v.Body))
				s.note("value_content_type", v.Header.Get("Content-Type"))
				s.note("reference_attachment", refNote)
				return verdict(v.ok() && len(v.Body) > 0), fmt.Sprintf(
					"fileAttachment $value %s, %d bytes (declared size %d), Content-Type %q; %s",
					v.summary(), len(v.Body), size, v.Header.Get("Content-Type"), refNote)
			case "#microsoft.graph.referenceAttachment", "#microsoft.graph.itemAttachment":
				if refNote == "" {
					v := s.call("GET", "/me/messages/"+mid+"/attachments/"+aid+"/$value", nil)
					refNote = fmt.Sprintf("%s $value %s", strings.TrimPrefix(kind, "#microsoft.graph."), v.summary())
				}
			}
		}
	}
	return statusInfo, "no fileAttachment among the 15 latest messages with attachments; " + refNote
}

func probeDraftCreateFields(s *spike) (string, string) {
	subject := spikeMarker + " draft-create-fields " + stamp()
	d := s.createDraft(map[string]any{
		"subject":       subject,
		"from":          recipients(s.meAddress)[0],
		"toRecipients":  recipients(s.attendee),
		"ccRecipients":  recipients("cc@example.com"),
		"bccRecipients": recipients("bcc@example.com"),
		"body":          map[string]any{"contentType": "text", "content": "moose spike draft body\nsecond line"},
	})
	if !d.ok() {
		return statusFail, "create: " + d.summary()
	}
	id := gs(d.JSON, "id")
	createMID := gs(d.JSON, "internetMessageId")
	r := s.call("GET", q("/me/messages/"+id, "$select", "id,internetMessageId,from,toRecipients,ccRecipients,bccRecipients,subject,body,isDraft"),
		nil, prefer(`outlook.body-content-type="text"`))
	readMID := gs(r.JSON, "internetMessageId")
	s.note("create_has_internetMessageId", createMID != "")
	s.note("read_matches_create", readMID == createMID && gs(r.JSON, "id") == id)
	s.note("body_content_type_on_create_answer", gs(d.JSON, "body", "contentType"))
	s.note("bcc_kept", len(arr(r.JSON, "bccRecipients")) == 1)
	return verdict(createMID != "" && readMID == createMID && gs(r.JSON, "id") == id), fmt.Sprintf(
		"create %s; internetMessageId in create answer=%v, same on read=%v; id stable=%v; body type on create answer %q; bcc kept=%v",
		d.summary(), createMID != "", readMID == createMID, gs(r.JSON, "id") == id, gs(d.JSON, "body", "contentType"),
		len(arr(r.JSON, "bccRecipients")) == 1)
}

func probeDraftValueHeaders(s *spike) (string, string) {
	d := s.createDraft(map[string]any{
		"subject":      spikeMarker + " draft-value-headers " + stamp(),
		"toRecipients": recipients("to@example.com"),
		"body":         map[string]any{"contentType": "text", "content": "moose spike"},
	})
	if !d.ok() {
		return statusFail, "create: " + d.summary()
	}
	id := gs(d.JSON, "id")
	sel := q("/me/messages/"+id, "$select", "lastModifiedDateTime,changeKey,internetMessageId")
	j1 := s.call("GET", sel, nil)
	v1 := s.call("GET", "/me/messages/"+id+"/$value", nil)
	time.Sleep(3 * time.Second)
	j2 := s.call("GET", sel, nil)
	v2 := s.call("GET", "/me/messages/"+id+"/$value", nil)
	n1, h1 := mimeHeaders(v1.Body)
	_, h2 := mimeHeaders(v2.Body)
	var changed []string
	for _, n := range n1 {
		if strings.Join(h1[n], "\n") != strings.Join(h2[n], "\n") {
			changed = append(changed, n)
		}
	}
	redactedHeaders := map[string]any{}
	for _, n := range n1 {
		redactedHeaders[n] = strings.Join(h1[n], "\n")
	}
	s.note("value_header_names", n1)
	s.note("value_headers_read1", redactedHeaders)
	s.note("value_headers_changed_between_reads", changed)
	lmSame := gs(j1.JSON, "lastModifiedDateTime") == gs(j2.JSON, "lastModifiedDateTime")
	ckSame := gs(j1.JSON, "changeKey") == gs(j2.JSON, "changeKey")
	s.note("lastModifiedDateTime_stable", lmSame)
	s.note("changeKey_stable", ckSame)
	return verdict(lmSame && ckSame), fmt.Sprintf(
		"$value %s; %d headers %v; changed between reads %v; lastModifiedDateTime stable=%v, changeKey stable=%v",
		v1.summary(), len(n1), n1, changed, lmSame, ckSame)
}

func probeDraftPermanentDelete(s *spike) (string, string) {
	subject := spikeMarker + " draft-permanent-delete " + stamp()
	d := s.createDraft(map[string]any{"subject": subject})
	if !d.ok() {
		return statusFail, "create: " + d.summary()
	}
	id := gs(d.JSON, "id")
	del := s.call("POST", "/me/messages/"+id+"/permanentDelete", nil)
	after := s.call("GET", q("/me/messages/"+id, "$select", "id"), nil)
	time.Sleep(3 * time.Second)
	trash := s.call("GET", q("/me/mailFolders/deleteditems/messages", "$filter", "subject eq '"+subject+"'", "$select", "id"), nil)
	inTrash := len(arr(trash.JSON, "value"))
	return verdict(del.Status == 204 && after.Status == 404 && inTrash == 0), fmt.Sprintf(
		"permanentDelete %s; GET afterwards %s; copies in deleteditems %d (lookup %s)",
		del.summary(), after.summary(), inTrash, trash.summary())
}

func probeDraftReplyHeaders(s *spike) (string, string) {
	reply := s.createDraft(map[string]any{
		"subject": spikeMarker + " draft-reply-headers " + stamp(),
		"internetMessageHeaders": []map[string]string{
			{"name": "In-Reply-To", "value": "<spike-parent@example.invalid>"},
			{"name": "References", "value": "<spike-parent@example.invalid>"},
		},
	})
	custom := s.createDraft(map[string]any{
		"subject":                spikeMarker + " draft-reply-headers x- " + stamp(),
		"internetMessageHeaders": []map[string]string{{"name": "x-moose-spike", "value": "1"}},
	})
	// What moose relies on: createReply joins the conversation and stores the
	// reply headers where GetDraftRaw reads them. Nothing is sent.
	in := s.call("GET", q("/me/mailFolders/inbox/messages", "$top", "1", "$select", "id,internetMessageId,conversationId"), nil)
	orig := firstOf(in.JSON)
	if orig == nil {
		return statusInfo, "the inbox is empty; send the account a message and rerun"
	}
	cr := s.call("POST", "/me/messages/"+gs(orig, "id")+"/createReply", map[string]any{"message": map[string]any{
		"subject": spikeMarker + " createReply " + stamp(), "body": map[string]any{"contentType": "text", "content": "moose spike"}}})
	id := gs(cr.JSON, "id")
	if id != "" {
		s.later(func() { s.discardMessage(id) })
	}
	got := s.call("GET", q("/me/messages/"+id, "$select", "id,conversationId", "$expand",
		"singleValueExtendedProperties($filter=id eq 'String 0x1042' or id eq 'String 0x1039')"), nil)
	named := 0
	for _, p := range arr(got.JSON, "singleValueExtendedProperties") {
		if strings.Contains(gs(p, "value"), gs(orig, "internetMessageId")) {
			named++
		}
	}
	same := id != "" && gs(got.JSON, "conversationId") == gs(orig, "conversationId")
	return verdict(!reply.ok() && custom.ok() && same && named == 2), fmt.Sprintf(
		"In-Reply-To/References on create: %s (%s); x- header on create: %s; createReply %s, in the original's conversation=%v, reply properties naming the original=%d of 2",
		reply.summary(), firstLine(gs(reply.JSON, "error", "message")), custom.summary(), cr.summary(), same, named)
}

func probeSendRejection(s *spike) (string, string) {
	var parts []string
	try := func(label string, to []map[string]any) {
		fields := map[string]any{"subject": spikeMarker + " send-rejection " + label + " " + stamp()}
		if to != nil {
			fields["toRecipients"] = to
		}
		d := s.createDraft(fields)
		if !d.ok() {
			parts = append(parts, fmt.Sprintf("%s: create %s", label, d.summary()))
			return
		}
		sent := s.call("POST", "/me/messages/"+gs(d.JSON, "id")+"/send", nil)
		parts = append(parts, fmt.Sprintf("%s: send %s", label, sent.summary()))
	}
	try("not-an-address", recipients("not-an-address"))
	try("no-recipients", nil)
	s.note("results", parts)
	return statusInfo, strings.Join(parts, "; ")
}

// createTracked creates a draft and records its ImmutableId and internetMessageId;
// the caller sends it and pollSent follows it to Sent Items.
func (s *spike) createTracked(label string, fields map[string]any) map[string]any {
	rep := map[string]any{"label": label}
	d := s.createDraft(fields)
	rep["create"] = d.summary()
	if !d.ok() {
		return rep
	}
	id, mid := gs(d.JSON, "id"), gs(d.JSON, "internetMessageId")
	if mid == "" {
		mid = gs(s.call("GET", q("/me/messages/"+id, "$select", "internetMessageId"), nil).JSON, "internetMessageId")
	}
	rep["id"], rep["internetMessageId"] = id, mid
	return rep
}

func (s *spike) pollSent(rep map[string]any) {
	id, _ := rep["id"].(string)
	mid, _ := rep["internetMessageId"].(string)
	sent := s.folderID("sentitems")
	start := time.Now()
	for time.Since(start) < 2*time.Minute {
		g := s.call("GET", q("/me/messages/"+id, "$select", "id,parentFolderId,internetMessageId,isDraft"), nil)
		if g.ok() && gs(g.JSON, "parentFolderId") == sent {
			rep["in_sentitems_after_s"] = int(time.Since(start).Seconds())
			rep["same_id"] = gs(g.JSON, "id") == id
			rep["same_internetMessageId"] = gs(g.JSON, "internetMessageId") == mid
			rep["isDraft"] = get(g.JSON, "isDraft")
			break
		}
		rep["last_poll"] = g.summary()
		time.Sleep(5 * time.Second)
	}
	if _, ok := rep["in_sentitems_after_s"]; !ok {
		rep["in_sentitems_after_s"] = -1
	}
	if mid != "" {
		f := s.call("GET", q("/me/mailFolders/sentitems/messages", "$filter", "internetMessageId eq '"+mid+"'", "$select", "id"), nil)
		hits := arr(f.JSON, "value")
		rep["sentitems_by_internetMessageId"] = len(hits)
		if len(hits) == 1 {
			rep["lookup_id_equals_draft_id"] = gs(hits[0], "id") == id
		}
	}
}

func correlated(rep map[string]any) bool {
	return rep["same_id"] == true && rep["same_internetMessageId"] == true
}

func probeSendCorrelation(s *spike) (string, string) {
	body := func(subject string) map[string]any {
		return map[string]any{
			"subject":      subject,
			"toRecipients": recipients(s.attendee),
			"body":         map[string]any{"contentType": "text", "content": "moose spike send-correlation probe. No reply needed."},
		}
	}
	one := s.createTracked("single", body(spikeMarker+" send-correlation "+stamp()))
	if id, _ := one["id"].(string); id != "" {
		one["send"] = s.call("POST", "/me/messages/"+id+"/send", nil).summary()
		s.pollSent(one)
	}
	twinSubject := spikeMarker + " send-correlation twin " + stamp()
	a := s.createTracked("twin-a", body(twinSubject))
	b := s.createTracked("twin-b", body(twinSubject))
	for _, r := range []map[string]any{a, b} {
		if id, _ := r["id"].(string); id != "" {
			r["send"] = s.call("POST", "/me/messages/"+id+"/send", nil).summary()
		}
	}
	for _, r := range []map[string]any{a, b} {
		if r["id"] != nil {
			s.pollSent(r)
		}
	}
	twinsDistinct := a["internetMessageId"] != b["internetMessageId"] && a["id"] != b["id"]
	s.note("single", one)
	s.note("twin_a", a)
	s.note("twin_b", b)
	s.note("twins_distinct_ids", twinsDistinct)
	ok := correlated(one) && correlated(a) && correlated(b) && twinsDistinct
	return verdict(ok), fmt.Sprintf(
		"single: send %v, sent after %vs, same id=%v, same internetMessageId=%v; twins: distinct=%v, a correlated=%v, b correlated=%v",
		one["send"], one["in_sentitems_after_s"], one["same_id"], one["same_internetMessageId"], twinsDistinct, correlated(a), correlated(b))
}

func probeSentCopyFields(s *spike) (string, string) {
	subject := spikeMarker + " sent-copy-fields " + stamp()
	bodyText := "moose spike sent-copy-fields\r\nline two with trailing space  \nline three"
	rep := s.createTracked("sent-copy", map[string]any{
		"subject":       subject,
		"toRecipients":  recipients(s.meAddress),
		"bccRecipients": recipients(s.attendee),
		"body":          map[string]any{"contentType": "text", "content": bodyText},
	})
	id, _ := rep["id"].(string)
	if id == "" {
		return statusFail, "create: " + fmt.Sprint(rep["create"])
	}
	rep["send"] = s.call("POST", "/me/messages/"+id+"/send", nil).summary()
	s.pollSent(rep)
	g := s.call("GET", q("/me/messages/"+id, "$select", "from,toRecipients,ccRecipients,bccRecipients,subject,body,parentFolderId"),
		nil, prefer(`outlook.body-content-type="text"`))
	raw := s.call("GET", "/me/messages/"+id+"/$value", nil)
	names, hv := mimeHeaders(raw.Body)
	addrOf := func(path string) []string {
		var out []string
		for _, r := range arr(g.JSON, path) {
			out = append(out, strings.ToLower(gs(r, "emailAddress", "address")))
		}
		return out
	}
	norm := func(t string) string {
		t = strings.ReplaceAll(t, "\r\n", "\n")
		lines := strings.Split(t, "\n")
		for i := range lines {
			lines[i] = strings.TrimRight(lines[i], " \t")
		}
		return strings.TrimRight(strings.Join(lines, "\n"), "\n")
	}
	bccKept := slices.Equal(addrOf("bccRecipients"), []string{strings.ToLower(s.attendee)})
	toOK := slices.Equal(addrOf("toRecipients"), []string{strings.ToLower(s.meAddress)})
	subjOK := gs(g.JSON, "subject") == subject
	bodyOK := norm(gs(g.JSON, "body", "content")) == norm(bodyText)
	fromOK := strings.EqualFold(gs(g.JSON, "from", "emailAddress", "address"), s.meAddress)
	sel := map[string]any{}
	for _, n := range []string{"From", "To", "Cc", "Bcc", "Subject", "Message-ID", "Content-Type", "Content-Transfer-Encoding", "MIME-Version"} {
		if v, ok := hv[n]; ok {
			sel[n] = strings.Join(v, "\n")
		}
	}
	s.note("correlation", rep)
	s.note("sent_copy_value_header_names", names)
	s.note("sent_copy_value_selected_headers", sel)
	s.note("body_equal_after_normalising", bodyOK)
	_, rawBcc := hv["Bcc"]
	return verdict(bccKept && toOK && subjOK && bodyOK && fromOK), fmt.Sprintf(
		"in sentitems after %vs; from ok=%v, to ok=%v, bcc kept in JSON=%v, Bcc in $value=%v, subject equal=%v, body equal after normalising=%v",
		rep["in_sentitems_after_s"], fromOK, toOK, bccKept, rawBcc, subjOK, bodyOK)
}
