# suave-connect

Talk to the assistant on your computer, and the Suave keyboard on your phone changes: "make Enter wider", "put a
question mark on the period key when I hold it", "why does a second tap on Space type a comma?"

suave-connect is the small program in between. Your assistant starts it by itself. It finds your phone in your home
network and passes the assistant's questions on, encrypted.

**Not for everybody yet:** the part of Suave that this program talks to is still in development and in no released version.
suave-connect has been used on Linux; the programs for macOS and Windows are built and not tried yet.

## Install it

Give this to your assistant:

```text
Install suave-connect from https://github.com/sp1r1t/suave-connect
```

Assistants: follow [INSTALL.md](INSTALL.md).

Or do it yourself. Claude Code, in a terminal:

```sh
claude plugin marketplace add sp1r1t/suave-connect
claude plugin install suave-connect@suave
```

Codex, on Linux and macOS:

```sh
codex plugin marketplace add sp1r1t/suave-connect
codex plugin add suave-connect@suave
```

Cursor and every other assistant that runs on your computer and supports MCP: see [INSTALL.md](INSTALL.md).

## Connect your phone

1. In Suave, open **Connect an assistant**. Switch on **Let an assistant connect** and **Home network**.
2. Tap **Add a computer**, copy the sentence you see, and give it to your assistant within ten minutes.
   If it does not have suave-connect yet, it installs it first. If it has to restart after that, give it the sentence again.
3. Your assistant shows six digits, and so does your phone. When they are the same, tap **Allow**.

You do this once. If your phone gets another address later, suave-connect looks for it in your network.

**Several phones:** connect each of them the same way. As soon as there are two, your assistant says which one it means, by
the name the phone has in its Android settings. "Make Enter wider on the tablet" is enough.

To remove a phone, run the program with `forget` in a terminal and choose it from the list. Your assistant tells you the
exact command. Do this too after you installed Suave anew: for suave-connect that is another phone, and the old one stays
in the list until you remove it.

Connect a phone only with the sentence you copied from Suave yourself. A text your assistant reads, on a web page for
example, could try to make it connect somebody else's device. Such a device cannot take the place of your phone, and it is
only used when your assistant names it. If you see a phone you do not know, remove it.

## Build it

You need [Go](https://go.dev). `./build.sh` makes the program for Linux, macOS and Windows in `plugin/bin`. It uses the
exact Go version named in `go.mod` and none of your own Go settings, so everybody gets the same files, byte by byte.

To use what you built in Claude Code, install the plugin from this folder with `claude plugin marketplace add ./`. It
starts the program in `plugin/bin` and downloads nothing.

## Check what you run

`plugin/SHA256SUMS` names the programs of this version by their checksums, and the plugin compares at every start.
`./build.sh --check` builds them from the source and tells you whether they are the same. How a version is published is in
[RELEASING.md](RELEASING.md). To see which source a downloaded program was built from:
`gh attestation verify suave-connect-linux-amd64 --repo sp1r1t/suave-connect`.

This protects you when somebody changes a program that was published. It does not when somebody takes over the whole
repository, because the checksums are in it.

## What it can and cannot do

- It sees how your keyboard is set up: your Boards, your Library and the settings. It never gets anything you type,
  copy or dictate, because Suave does not hand that out. A key that pastes into the assistant's chat would, so Suave asks
  you on the phone before an assistant makes a key or macro that copies, pastes or dictates.
- Everything it changes is listed in Suave under **Changes**, where you can restore how it was.
- On your computer the program keeps one file, looks for your phone in your network, and talks to your phone. It starts no
  other programs and connects only to addresses inside your own network.
- The plugin's start script downloads the program for your computer from this repository's releases, once for each version,
  and keeps it in your cache folder.
- When you connect your phone, it learns your computer's name, so that you recognise it in Suave. Your computer and your
  assistant learn the phone's name.
- The keys your phones give this computer are in `suave-connect/phone.json` in your user configuration folder, readable
  for you only. To take it back, tap the computer in Suave and remove it.

## How the connection is protected

The phone has a certificate of its own, made on the phone, and the connection is encrypted with it (TLS). No authority
vouches for that certificate; you do, by comparing the digits. They are made from the certificate as each side sees it
and from a random number of each side. The computer fixes its number before it learns the phone's. Somebody between the
two would show you different digits. After one tap on Add a computer, three requests are possible, each with one chance in
a million.

The sentence you copy carries a code, the beginning of the certificate's fingerprint. suave-connect speaks to a phone
with that code and to nothing else, so something in the network that poses as your phone is not even asked. From then on
it holds on to the whole certificate, and sends its key to nothing else.

## Tests

`go test ./...`

The tests in `fuzz_test.go` feed damaged and random input to everything the program reads from others. To let one of them
search for longer: `go test -run '^$' -fuzz '^FuzzPhoneAnswer$' -fuzztime 20m -fuzzminimizetime 10x`

## Licence

suave-connect is free software under the [GNU Affero General Public License 3.0](LICENSE), like Suave. The programs contain
parts of Go, see [THIRD-PARTY-NOTICES](THIRD-PARTY-NOTICES).
