// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// webplay opens a web page in WebKit, the engine of Safari, in a window
// outside the screen, since WebKit suspends a page without one, runs a script in it once it has loaded, and prints each
// line the script gives to window.webkit.messageHandlers.say. It exits
// with status 0 when the script says "done", and with status 1 when the
// script fails or SECONDS pass first. It keeps nothing on disk, so that a
// page never runs a script cached by an earlier run, and takes any TLS
// certificate, so that tests can serve the page over HTTP/2.
//
// Usage: webplay URL SCRIPT-FILE SECONDS
import Cocoa
import WebKit

let args = CommandLine.arguments
guard args.count == 4, let url = URL(string: args[1]), let seconds = Double(args[3]),
      let script = try? String(contentsOfFile: args[2], encoding: .utf8) else {
    FileHandle.standardError.write("usage: webplay URL SCRIPT-FILE SECONDS\n".data(using: .utf8)!)
    exit(2)
}

func say(_ s: String) {
    print(s)
    fflush(stdout)
}

final class Page: NSObject, WKScriptMessageHandler, WKNavigationDelegate {
    let script: String

    init(script: String) {
        self.script = script
    }

    func userContentController(_ c: WKUserContentController, didReceive message: WKScriptMessage) {
        let line = "\(message.body)"
        say(line)
        if line == "done" {
            exit(0)
        }
    }

    func webView(_ view: WKWebView, didFinish navigation: WKNavigation!) {
        view.evaluateJavaScript(script) { _, error in
            if let error = error {
                say("the script failed: \(error)")
                exit(1)
            }
        }
    }

    func webView(_ view: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        say("the page did not load: \(error.localizedDescription)")
        exit(1)
    }

    func webView(_ view: WKWebView, didReceive challenge: URLAuthenticationChallenge, completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        if let trust = challenge.protectionSpace.serverTrust {
            completionHandler(.useCredential, URLCredential(trust: trust))
        } else {
            completionHandler(.performDefaultHandling, nil)
        }
    }
}

let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let page = Page(script: script)
let conf = WKWebViewConfiguration()
conf.websiteDataStore = .nonPersistent()
conf.userContentController.add(page, name: "say")
// As in Safari, only a press may start sound; evaluateJavaScript counts
// as one.
conf.mediaTypesRequiringUserActionForPlayback = .all
// WebKit takes the window for hidden while the Mac's screen is locked, and
// would suspend the page.
conf.preferences.inactiveSchedulingPolicy = .none
let view = WKWebView(frame: NSRect(x: 0, y: 0, width: 800, height: 800), configuration: conf)
view.navigationDelegate = page
let window = NSWindow(contentRect: NSRect(x: -5000, y: -5000, width: 800, height: 800), styleMask: [.borderless], backing: .buffered, defer: false)
window.contentView = view
window.orderBack(nil)
view.load(URLRequest(url: url))
DispatchQueue.main.asyncAfter(deadline: .now() + seconds) {
    say("the script did not finish within \(Int(seconds)) seconds")
    exit(1)
}
app.run()
