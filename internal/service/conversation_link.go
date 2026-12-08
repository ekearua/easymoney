package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/store"
)

// startLinkAccounts opens cross-channel account linking.
// WhatsApp accounts can show a one-time code for another channel to enter.
// Non-WhatsApp channels can enter a WhatsApp number (legacy anchor) or enter
// a code shown by another logged-in account.
func (s *ConversationService) startLinkAccounts(ctx context.Context, channel, recipient string, user store.User, session store.Session) error {
	if !s.cfg.LinkAccountsEnabled {
		return s.sendText(ctx, channel, recipient, "Account linking isn't available right now. Type MENU to see your options.")
	}
	switch channel {
	case ChannelSMS, ChannelAPI, ChannelCheckout:
		return s.sendText(ctx, channel, recipient, "Account linking isn't available on this channel. Use WhatsApp, Instagram, Telegram, TikTok, or Facebook Messenger instead.")
	}
	session.Data = map[string]string{}
	if channel == ChannelWhatsApp {
		session.State = "link_choose"
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.sendText(ctx, channel, recipient,
			"Link accounts\n\nReply with:\n1. *Show code* - get a code to enter on another channel\n2. *Enter code* - enter a code shown on another channel\n\nType MENU to cancel.")
	}
	// Already linked to a WhatsApp account.
	if user.WhatsAppNumber != "" {
		return s.sendText(ctx, channel, recipient,
			"You're already linked. Your WhatsApp payments, receipts, and wallet are shared across your connected channels. Type MENU to continue.")
	}
	session.State = "link_choose"
	if err := s.saveSession(ctx, session); err != nil {
		return err
	}
	return s.sendText(ctx, channel, recipient,
		"Link accounts\n\nReply with:\n1. *WhatsApp number* - link using your WhatsApp account number\n2. *Enter code* - enter a code shown on your other account\n3. *Show code* - show a code for your other account to enter\n\nType MENU to cancel.")
}

func (s *ConversationService) handleLinkChoose(ctx context.Context, channel, recipient string, user store.User, session store.Session, input string) error {
	choice := strings.ToLower(strings.TrimSpace(input))
	switch {
	case choice == "1" && channel == ChannelWhatsApp, strings.Contains(choice, "show"):
		return s.startShowLinkCode(ctx, channel, recipient, user, session)
	case choice == "2" && channel == ChannelWhatsApp, strings.Contains(choice, "enter code"), choice == "2" && channel != ChannelWhatsApp:
		session.State = "link_enter_code"
		session.Data = map[string]string{}
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.sendText(ctx, channel, recipient, "Enter the 6-digit link code shown on your other account. It expires in a few minutes.")
	case choice == "1" && channel != ChannelWhatsApp, strings.Contains(choice, "whatsapp"), strings.Contains(choice, "number"):
		session.State = "link_phone"
		session.Data = map[string]string{}
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.sendText(ctx, channel, recipient,
			"Send the WhatsApp number your Xego account is registered with, with or without +.\nExample: +2348012345678")
	case choice == "3" && channel != ChannelWhatsApp:
		return s.startShowLinkCode(ctx, channel, recipient, user, session)
	default:
		return s.sendText(ctx, channel, recipient, "Reply with *Show code*, *Enter code*, or *WhatsApp number* (where available). Type MENU to cancel.")
	}
}

func (s *ConversationService) startShowLinkCode(ctx context.Context, channel, recipient string, user store.User, session store.Session) error {
	code, err := newEmailCode()
	if err != nil {
		return err
	}
	hashInput := linkCodeHashInput(code)
	if err := s.store.CreateLinkCodeRecord(ctx, user.ID, channel, code, hashInput, time.Now().Add(s.cfg.LinkCodeTTL)); err != nil {
		if err == store.ErrResendTooSoon {
			return s.sendText(ctx, channel, recipient, "A code was shown recently. Wait about a minute, then reply *Show code* again.")
		}
		return err
	}
	session.State = "link_show_code"
	session.Data = map[string]string{"link_code_shown": "1"}
	if err := s.saveSession(ctx, session); err != nil {
		return err
	}
	return s.sendText(ctx, channel, recipient,
		fmt.Sprintf("Your link code is *%s*.\n\nOn your other account/channel, open *Link accounts* and choose *Enter code*, then enter this code. It expires in a few minutes.\n\nType MENU when done.", code))
}

func (s *ConversationService) handleLinkShowCode(ctx context.Context, channel, recipient string, user store.User, session store.Session, input string) error {
	choice := strings.ToLower(strings.TrimSpace(input))
	if strings.Contains(choice, "show") || strings.Contains(choice, "new") || choice == "resend" {
		return s.startShowLinkCode(ctx, channel, recipient, user, session)
	}
	return s.sendText(ctx, channel, recipient, "Waiting for your other account to use this code. Reply *Show code* for a new code, or type MENU to cancel.")
}

func (s *ConversationService) handleLinkEnterCode(ctx context.Context, channel, recipient string, user store.User, session store.Session, input string) error {
	code := normalizeEmailCode(strings.TrimSpace(input))
	if code == "" || len(code) < 6 {
		return s.sendText(ctx, channel, recipient, "Enter the 6-digit code shown on your other account.")
	}
	targetID, ok, err := s.store.ConsumeLinkCode(ctx, code, linkCodeHashInput(code))
	if err != nil {
		return err
	}
	if !ok {
		return s.sendText(ctx, channel, recipient, "That code didn't match or has expired. Check the code on your other account and try again, or type MENU.")
	}
	canonical, err := s.store.UserByID(ctx, targetID)
	if err != nil {
		return err
	}
	if canonical.ID == uuid.Nil {
		return s.sendText(ctx, channel, recipient, "That code is no longer valid. Type MENU and try again.")
	}
	// Resolve tombstone just in case.
	if canonical.MergedIntoID.Valid {
		resolved, err := s.store.ResolvePrimaryUser(ctx, canonical.ID)
		if err != nil {
			return err
		}
		canonical = resolved
	}
	if canonical.ID == user.ID {
		return s.sendText(ctx, channel, recipient, "That code belongs to this same account. You're already on the right account.")
	}
	if existingHandle, _ := channelHandleForUser(canonical, channel); existingHandle != "" {
		return s.sendText(ctx, channel, recipient, "This account is already linked to a "+channelDisplayName(channel)+" account. Type MENU to continue.")
	}
	handle, username := channelHandleForUser(user, channel)
	// Merge current account into the account that showed the code (canonical target).
	if err := s.store.MergeUsers(ctx, user.ID, canonical.ID, channel, handle, username); err != nil {
		return s.sendText(ctx, channel, recipient, "Something went wrong while linking your accounts. Please try again.")
	}
	session.State, session.Data = "menu", map[string]string{}
	if err := s.saveSession(ctx, session); err != nil {
		return err
	}
	if err := s.sendText(ctx, channel, recipient,
		fmt.Sprintf("You're all linked up. Your %s account is now connected to your Xego account - payments, receipts, and your wallet are shared across both.", channelDisplayName(channel))); err != nil {
		return err
	}
	return s.sendMenu(ctx, channel, recipient, canonical)
}

// handleLinkPhone validates the submitted phone, checks it owns an Xego
// account, then sends the one-time link code to it on WhatsApp.
func (s *ConversationService) handleLinkPhone(ctx context.Context, channel, recipient string, user store.User, session store.Session, input string) error {
	phone := normalizePhone(input)
	if len(phone) < 8 || len(phone) > 16 {
		return s.sendText(ctx, channel, recipient, "That doesn't look like a valid phone number. Send the full number, e.g. +2348012345678.")
	}
	canonical, err := s.store.FindUserByWhatsAppNumber(ctx, phone)
	if err != nil {
		return err
	}
	if canonical.ID == uuid.Nil {
		return s.sendText(ctx, channel, recipient,
			"No Xego account is registered with that number yet.\n\nIf your other account is on Telegram/Instagram/TikTok/Facebook, open Link accounts there and choose *Show code*, then come back here and choose *Enter code*.")
	}
	if canonical.ID == user.ID || user.WhatsAppNumber != "" {
		return s.sendText(ctx, channel, recipient, "That number already belongs to this account. You're all linked up.")
	}
	return s.sendLinkCode(ctx, channel, recipient, user, session, phone)
}

// sendLinkCode mints a fresh one-time code, stores its hash, and delivers it
// to the claimed WhatsApp number (demo code in chat when configured).
func (s *ConversationService) sendLinkCode(ctx context.Context, channel, recipient string, user store.User, session store.Session, phone string) error {
	code, err := newEmailCode()
	if err != nil {
		return err
	}
	codeHash, err := linkCodeHash(phone, code)
	if err != nil {
		return err
	}
	if err := s.store.CreateLinkRequest(ctx, user.ID, channel, phone, codeHash, time.Now().Add(s.cfg.LinkCodeTTL)); err != nil {
		if err == store.ErrResendTooSoon {
			return s.sendText(ctx, channel, recipient, "A code was sent very recently. Wait about a minute, then type RESEND.")
		}
		return err
	}
	session.State = "link_code"
	session.Data["link_phone"] = phone
	if err := s.saveSession(ctx, session); err != nil {
		return err
	}
	if s.cfg.LinkDemoCodeInChat {
		return s.sendText(ctx, channel, recipient,
			fmt.Sprintf("[Demo] Your Xego link code is %s. It expires in a few minutes - send it here to finish linking.", code))
	}
	messenger, err := s.messengerFor(ChannelWhatsApp)
	if err != nil {
		return s.sendText(ctx, channel, recipient, "Linking isn't available right now. Please try again in a few minutes.")
	}
	if err := messenger.SendText(ctx, phone, fmt.Sprintf("Your Xego account link code is %s. Reply with it in the chat where you started linking. It expires in a few minutes.", code)); err != nil {
		return s.sendText(ctx, channel, recipient, "We couldn't deliver your code just now. Please try again in a moment.")
	}
	return s.sendText(ctx, channel, recipient,
		fmt.Sprintf("We sent a 6-digit code to %s on WhatsApp.\n\nSend it here to link this account, or type RESEND to get a new one.", phone))
}

// handleLinkCode verifies the submitted code and merges this channel row into
// the WhatsApp account that owns the phone number.
func (s *ConversationService) handleLinkCode(ctx context.Context, channel, recipient string, user store.User, session store.Session, input string) error {
	phone := session.Data["link_phone"]
	if phone == "" {
		session.State, session.Data = "link_phone", map[string]string{}
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.sendText(ctx, channel, recipient, "Let's start over. Send the WhatsApp number your Xego account is registered with.")
	}
	if strings.EqualFold(strings.TrimSpace(input), "resend") {
		return s.sendLinkCode(ctx, channel, recipient, user, session, phone)
	}
	ok, err := s.store.VerifyLinkRequest(ctx, user.ID, channel, phone, linkCodeDigest(phone, input))
	if err != nil {
		return err
	}
	if !ok {
		return s.sendText(ctx, channel, recipient, "That code didn't match. Check the code WhatsApp sent you and try again, or type RESEND.")
	}
	canonical, err := s.store.FindUserByWhatsAppNumber(ctx, phone)
	if err != nil {
		return err
	}
	if canonical.ID == uuid.Nil {
		return s.sendText(ctx, channel, recipient, "That WhatsApp number no longer matches an Xego account. Type MENU to return to the main menu.")
	}
	if canonical.ID == user.ID {
		return s.sendText(ctx, channel, recipient, "That number already belongs to this account. You're all linked up.")
	}
	handle, username := channelHandleForUser(user, channel)
	if err := s.store.MergeUsers(ctx, user.ID, canonical.ID, channel, handle, username); err != nil {
		return s.sendText(ctx, channel, recipient, "Something went wrong while linking your accounts. Please try again.")
	}
	session.State, session.Data = "menu", map[string]string{}
	if err := s.saveSession(ctx, session); err != nil {
		return err
	}
	if err := s.sendText(ctx, channel, recipient,
		fmt.Sprintf("You're all linked up. Your %s account is now connected to your Xego WhatsApp account - payments, receipts, and your wallet are shared across both.", channelDisplayName(channel))); err != nil {
		return err
	}
	return s.sendMenu(ctx, channel, recipient, canonical)
}

// channelHandleForUser returns the (handle, username) of a channel row so it
// can be transferred onto the surviving account during a merge.
func channelHandleForUser(user store.User, channel string) (string, string) {
	switch channel {
	case ChannelInstagram:
		return user.InstagramIGSID.String, user.InstagramUsername
	case ChannelFacebookMessenger:
		return user.FacebookMessengerPSID.String, user.FacebookMessengerUsername
	case ChannelTikTok:
		return user.TikTokOpenID.String, user.TikTokUsername
	case ChannelTelegram:
		return user.TelegramChatID.String, user.TelegramUsername
	case ChannelWhatsApp:
		return user.WhatsAppNumber, ""
	}
	return "", ""
}

func channelDisplayName(channel string) string {
	switch channel {
	case ChannelInstagram:
		return "Instagram"
	case ChannelFacebookMessenger:
		return "Facebook Messenger"
	case ChannelTikTok:
		return "TikTok"
	case ChannelTelegram:
		return "Telegram"
	case ChannelWhatsApp:
		return "WhatsApp"
	}
	return channel
}
