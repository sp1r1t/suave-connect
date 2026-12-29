# suave-connect

Talk to the assistant on your computer, and the Suave keyboard on your phone changes: "make Enter wider", "put a
question mark on the period key when I hold it", "why does a second tap on Space type a comma?"

suave-connect is the small program in between. Your assistant starts it by itself. It finds your phone in your home
network and passes the assistant's questions on, encrypted.

## Connect your phone

1. In Suave, open **Connect an assistant**. Switch on **Let an assistant connect** and **Home network**.
2. Tap **Add a computer**, copy the sentence you see, and give it to your assistant within ten minutes.
3. Your assistant shows six digits, and so does your phone. When they are the same, tap **Allow**.

You do this once. If your phone gets another address later, suave-connect finds it again.

## Build it

You need [Go](https://go.dev). `./build.sh` makes the program for Linux, macOS and Windows in `plugin/bin`.

Claude Code, from this folder:

```sh
claude plugin marketplace add ./
claude plugin install suave-connect@suave
```

In a session that is already open, run `/reload-plugins`.

Any other assistant that supports MCP: add the program for your computer from `plugin/bin` as a server that is started
with a command. It needs no arguments.

## What it can and cannot do

- It sees how your keyboard is set up: your Boards, your Library and the settings. It never gets anything you type,
  copy or dictate, because Suave does not hand that out.
- Everything it changes is listed in Suave under **Changes**, where you can restore how it was.
- The key your phone gives this computer is in `suave-connect/phone.json` in your user configuration folder, readable
  for you only. To take it back, tap the computer in Suave and remove it.

## How the connection is protected

The phone has a certificate of its own, made on the phone, and the connection is encrypted with it (TLS). No authority
vouches for that certificate; you do, by comparing the digits. They are made from the certificate as each side sees it
and from a random number of each side. The computer fixes its number before it learns the phone's. Somebody between the
two has one guess in a million, and you would see different digits.

The sentence you copy carries a code, the beginning of the certificate's fingerprint. suave-connect speaks to a phone
with that code and to nothing else, so something in the network that poses as your phone is not even asked. From then on
it holds on to the whole certificate, and sends its key to nothing else.

## Tests

`go test ./...`
