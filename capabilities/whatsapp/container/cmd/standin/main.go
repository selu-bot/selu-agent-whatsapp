// standin is the capability's server with the stand-in link of the tests
// in place of WhatsApp.  It is for trying the skill inside a running Selu
// without an account: everything but the link is the real thing (the gRPC
// server, the encrypted store, the rules), and nothing in this binary can
// reach WhatsApp, because the package that can is not linked into it.
//
// It is built by the "standin" target of the Dockerfile and is not part of
// the released image.  What WhatsApp would do is told to it through a file:
//
//	docker exec <container> sh -c 'echo pair > /tmp/standin'
//
//	pair              the phone accepted the pairing code
//	message <text>    Anna writes in her direct chat
//	group <text>      Bert mentions the person in a group
//	logout            the linked device was removed on the phone
//
// Whether the stand-in is linked is kept in the store, so it is still
// linked after the container was restarted, the way a real link is.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"selu-agent-whatsapp/internal/config"
	"selu-agent-whatsapp/internal/link"
	"selu-agent-whatsapp/internal/link/linktest"
	"selu-agent-whatsapp/internal/server"
	"selu-agent-whatsapp/internal/store"
)

const (
	commandFile = "/tmp/standin"
	metaLinked  = "standin_linked"
	account     = "+00 000 0000000 (stand-in)"
	anna        = "000000000001@s.whatsapp.net"
	bert        = "000000000002@s.whatsapp.net"
	group       = "000000000000000001@g.us"
)

func main() {
	cfg := config.FromEnv()
	log.Print("STAND-IN LINK: this container never talks to WhatsApp")
	server.Run(server.New(cfg, func(_ context.Context, st *store.Store, _ config.Config) (link.Link, error) {
		fake := linktest.New()
		fake.Set(func(f *linktest.Fake) {
			f.IsLinked = st.Meta(metaLinked) == "1"
			f.Number = account
			f.Codes = []string{"STND-IN01", "STND-IN02", "STND-IN03"}
			f.AddressBook[anna] = "Anna Stand-in"
			f.AddressBook[bert] = "Bert Stand-in"
			f.Groups[group] = link.GroupFacts{Name: "Stand-in group", Member: true}
		})
		go commands(fake, st)
		return fake, nil
	}))
}

func commands(fake *linktest.Fake, st *store.Store) {
	n := 0
	for range time.Tick(300 * time.Millisecond) {
		raw, err := os.ReadFile(commandFile)
		if err != nil {
			continue
		}
		os.Remove(commandFile)
		word, rest, _ := strings.Cut(strings.TrimSpace(string(raw)), " ")
		n++
		id := fmt.Sprintf("STANDIN%d", n)
		log.Printf("stand-in: %s", word)
		switch word {
		case "pair":
			fake.Set(func(f *linktest.Fake) { f.IsLinked, f.IsConnected = true, true })
			if err := st.SetMeta(metaLinked, "1"); err != nil {
				log.Printf("stand-in: %v", err)
			}
			fake.Emit(link.EvPaired{Account: account})
			fake.Emit(link.EvConnected{})
		case "message":
			fake.Emit(link.EvMessage{Message: link.Message{ID: id, Chat: anna, Kind: link.Direct, Sender: anna,
				SenderName: "Anna", Time: time.Now(), Text: rest}})
		case "group":
			fake.Emit(link.EvMessage{Message: link.Message{ID: id, Chat: group, Kind: link.Group, Sender: bert,
				SenderName: "Bert", Time: time.Now(), Text: rest, MentionsMe: true}})
		case "logout":
			fake.Set(func(f *linktest.Fake) { f.IsLinked, f.IsConnected = false, false })
			if err := st.SetMeta(metaLinked, "0"); err != nil {
				log.Printf("stand-in: %v", err)
			}
			fake.Emit(link.EvStopped{Reason: link.LoggedOut})
		default:
			log.Printf("stand-in: unknown command %q", word)
		}
	}
}
