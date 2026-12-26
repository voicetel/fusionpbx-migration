package runtime

import (
	"strings"

	"fusionpbx-migration/internal/model"
)

// MessageCount is what a phone's message-waiting lamp shows: the new and
// saved messages of the mailbox behind a SIP user.
type MessageCount struct {
	DomainSid, Username string
	New, Saved          int
}

// messagesChanged tells whoever reports the counts to look again.
func (in *Interpreter) messagesChanged() {
	if in.OnMessages != nil {
		in.OnMessages()
	}
}

// Provisioned is the VoiceML side of the current configuration.
func (in *Interpreter) Provisioned() model.Provisioned { return in.snap().cfg.Provisioned }

// MessageCounts lists the lamps of the migrated phones, with what other
// instances changed. As in message_waiting.lua, a mailbox lights the phones
// of the extension with its number or number alias, and those that name it as
// their MWI account; for a phone with both, the MWI account counts, as when
// it registers with FreeSWITCH.
func (in *Interpreter) MessageCounts() []MessageCount {
	in.toggles.refresh()
	sn := in.snap()
	overrides, index := in.vmSnapshot()

	type count struct{ fresh, saved int }
	counts := map[string]count{} // by mailbox uuid
	add := func(box, status string) {
		c := counts[box]
		switch status {
		case "":
			c.fresh++
		case "saved":
			c.saved++
		}
		counts[box] = c
	}
	for i := range sn.cfg.Voicemails {
		box := &sn.cfg.Voicemails[i]
		for j := range box.Messages {
			m := &box.Messages[j]
			add(box.UUID, vmStatus(overrides, m.UUID, m.Status))
		}
	}
	for key, entry := range index {
		add(entry.BoxUUID, vmStatus(overrides, key, ""))
	}

	var out []MessageCount
	for i := range sn.cfg.Extensions {
		x := &sn.cfg.Extensions[i]
		sid, user := sn.cfg.Provisioned.SIPDomainSids[x.DomainUUID], sn.cfg.Provisioned.Extensions[x.UUID]
		if sid == "" || user == "" {
			continue
		}
		box := sn.lampMailbox(x)
		if box == nil {
			continue
		}
		c := counts[box.UUID]
		if !box.Enabled {
			c = count{} // mwi_subscribe.lua tells a phone nothing about it
		}
		out = append(out, MessageCount{DomainSid: sid, Username: user, New: c.fresh, Saved: c.saved})
	}
	return out
}

// lampMailbox is the mailbox that lights an extension's phones.
// message_waiting.lua, which tells the phones of a change, knows the MWI
// accounts of the mailbox's own domain only. A phone that registers has
// FreeSWITCH ask for its MWI account in whatever domain that names
// (sofia_reg.c, MESSAGE_QUERY), and mwi_subscribe.lua answers.
func (sn *snapshot) lampMailbox(x *model.Extension) *model.Voicemail {
	id, domain, _ := strings.Cut(x.MWIAccount, "@")
	uuid := x.DomainUUID
	if domain != "" && !strings.HasPrefix(domain, "$") { // $${domain} is its own
		uuid = ""
		if d := sn.domainsByName[strings.ToLower(domain)]; d != nil {
			uuid = d.UUID
		}
	}
	if box := sn.findVoicemail(uuid, strings.TrimSpace(id)); box != nil {
		return box
	}
	if box := sn.findVoicemail(x.DomainUUID, x.NumberAlias); box != nil {
		return box
	}
	return sn.findVoicemail(x.DomainUUID, x.Extension)
}
