package runtime

import (
	"net/url"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Webhook reads a VoiceML webhook into a Request. The HTTP server and the
// scenario replay (internal/verify) both build their requests here, so a
// golden cannot be recorded from a call the server would never see.
func (in *Interpreter) Webhook(domainUUID, endpoint string, query, form url.Values) Request {
	return Request{
		Endpoint:            endpoint,
		Call:                in.webhookCall(domainUUID, form),
		Query:               query,
		Digits:              form.Get("Digits"),
		DialCallStatus:      form.Get("DialCallStatus"),
		DialBridged:         form.Get("DialBridged"),
		ParentCallSid:       form.Get("ParentCallSid"),
		DialSipResponseCode: form.Get("DialSipResponseCode"),
		RecordingSid:        form.Get("RecordingSid"),
		RecordingURL:        form.Get("RecordingUrl"),
		RecordingDuration:   form.Get("RecordingDuration"),
		TranscriptionText:   form.Get("TranscriptionText"),
		TranscriptionStatus: form.Get("TranscriptionStatus"),
		ReferTransferTarget: form.Get("ReferTransferTarget"),
	}
}

// webhookCall is the call a webhook is about. A call from one of the
// domain's VoiceML SIP devices (From sip:<ext>@<its SIP domain>) or from a
// Voice SDK client named after an extension (From client:<ext>) is an internal
// call; every other call is an inbound call in the public context.
func (in *Interpreter) webhookCall(domainUUID string, form url.Values) *Call {
	from, to := form.Get("From"), form.Get("To")
	c := &Call{
		CallSid:           form.Get("CallSid"),
		DomainUUID:        domainUUID,
		DomainName:        in.DomainName(domainUUID),
		Context:           "public",
		DestinationNumber: strings.TrimPrefix(to, "+"),
		CallerIDNumber:    strings.TrimPrefix(from, "+"),
		CallerIDName:      form.Get("CallerName"),
		To:                to,
		From:              from,
	}
	if x, dialed, ok := in.ResolveSIPCaller(domainUUID, from, to); ok {
		c.PlacedBy(x, dialed)
	} else if x, dialed, ok := in.resolveClientCaller(domainUUID, from, to); ok {
		c.PlacedBy(x, dialed)
	}
	return c
}

// PlacedBy makes the call one that a migrated extension placed: it runs in
// the extension's user context with the extension's directory variables, as
// FreeSWITCH runs it after authentication.
func (c *Call) PlacedBy(x *model.Extension, dialed string) {
	c.Caller = x
	c.CallerIDNumber = x.Extension
	c.DestinationNumber = dialed
	c.Context = x.UserContext
	if c.Context == "" {
		c.Context = c.DomainName
	}
}
