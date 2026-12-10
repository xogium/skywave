// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// hlsplay plays an HLS stream with AVPlayer, Apple's own HLS client, for
// a number of seconds without sound output, and prints one line per
// event: status changes, playback position every second with how far
// playback is behind the wall clock by the stream's dates, timed metadata
// that holds text, stalls and errors, then a summary from the access
// log. Skywave's interop tests on macOS compile it with swiftc and run
// it against the server to check HLS playback as Safari and iOS do.
//
// Usage: hlsplay URL SECONDS
import AVFoundation
import Foundation

guard CommandLine.arguments.count == 3, let url = URL(string: CommandLine.arguments[1]),
      let seconds = Double(CommandLine.arguments[2]) else {
    FileHandle.standardError.write("usage: hlsplay URL SECONDS\n".data(using: .utf8)!)
    exit(2)
}

func say(_ s: String) {
    print(s)
    fflush(stdout)
}

final class MetadataReader: NSObject, AVPlayerItemMetadataOutputPushDelegate {
    func metadataOutput(_ output: AVPlayerItemMetadataOutput, didOutputTimedMetadataGroups groups: [AVTimedMetadataGroup], from track: AVPlayerItemTrack?) {
        for group in groups {
            for item in group.items {
                let key = item.identifier?.rawValue ?? "?"
                if let value = item.stringValue {
                    say("metadata \(key) \(value)")
                }
            }
        }
    }
}

let item = AVPlayerItem(url: url)
let reader = MetadataReader()
let output = AVPlayerItemMetadataOutput(identifiers: nil)
output.setDelegate(reader, queue: DispatchQueue.main)
item.add(output)
let player = AVPlayer(playerItem: item)
player.volume = 0
player.isMuted = true

var observers: [NSKeyValueObservation] = []
observers.append(item.observe(\.status) { item, _ in
    switch item.status {
    case .readyToPlay: say("status ready")
    case .failed: say("status failed \(item.error?.localizedDescription ?? "")")
    default: say("status unknown")
    }
})
NotificationCenter.default.addObserver(forName: .AVPlayerItemPlaybackStalled, object: item, queue: .main) { _ in say("stalled") }
NotificationCenter.default.addObserver(forName: .AVPlayerItemFailedToPlayToEndTime, object: item, queue: .main) { n in
    say("error \((n.userInfo?[AVPlayerItemFailedToPlayToEndTimeErrorKey] as? Error)?.localizedDescription ?? "")")
}
NotificationCenter.default.addObserver(forName: .AVPlayerItemNewErrorLogEntry, object: item, queue: .main) { _ in
    if let e = item.errorLog()?.events.last {
        say("errorlog \(e.errorStatusCode) \(e.errorDomain) \(e.errorComment ?? "")")
    }
}
player.addPeriodicTimeObserver(forInterval: CMTime(seconds: 1, preferredTimescale: 1), queue: .main) { t in
    say(String(format: "position %.2f rate %.1f", t.seconds, player.rate))
    if let date = item.currentDate() {
        say(String(format: "behind %.2f", Date().timeIntervalSince(date)))
    }
}
player.play()
DispatchQueue.main.asyncAfter(deadline: .now() + seconds) {
    if let log = item.accessLog()?.events.last {
        say("access segments=\(log.numberOfMediaRequests) stalls=\(log.numberOfStalls) dropped=\(log.numberOfDroppedVideoFrames)")
    }
    say("done")
    exit(0)
}
RunLoop.main.run()
