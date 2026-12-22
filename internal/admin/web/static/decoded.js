// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// decoded plays MP3 and AAC that it decodes in the page with WebCodecs,
// at a volume the page sets. Browsers on iPhones and iPads need it: they
// leave the volume of an audio element alone, and give Web Audio only
// silence for one that plays a live stream or HLS. The sound goes from
// Web Audio through an audio element, which keeps it going while the
// screen is locked. The server serves this file, mp4.js and skywave.js
// as one script.
const decoded = (() => {
  "use strict";

  // iPads name themselves a Mac, but no Mac has a touch screen.
  const needed = /iPhone|iPad|iPod/.test(navigator.userAgent) ||
    (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);

  // blockSeconds is how much sound goes to Web Audio at a time, and
  // leadSeconds how much is decoded before any of it is played, at first
  // and after running out.
  const blockSeconds = 0.2;
  const leadSeconds = 0.5;
  // maxErrors is how many times in a row decoding may fail before the
  // player gives up. A stream joined in the middle, or one that changed
  // source, may hold a frame that cannot be decoded alone.
  const maxErrors = 5;

  // usable holds the types this browser can play this way, and is empty
  // where that is not needed. WebCodecs is there only over HTTPS.
  const usable = new Set();
  if (needed && window.isSecureContext && window.AudioDecoder && window.AudioContext) {
    for (const [type, codec] of [["audio/mpeg", "mp3"], ["audio/aac", "mp4a.40.2"]]) {
      window.AudioDecoder.isConfigSupported({ codec, sampleRate: 44100, numberOfChannels: 2 }).then((answer) => {
        if (answer.supported) {
          usable.add(type);
        }
      }).catch(() => {}); // It then plays as in other browsers.
    }
  }

  // kindOf returns the type among those above that contentType is
  // another name of, or "".
  const kindOf = (contentType) => {
    const type = (contentType || "").split(";")[0].trim().toLowerCase();
    if (/^audio\/(x-)?(aac|aacp)$/.test(type)) {
      return "audio/aac";
    }
    return /^audio\/(x-)?(mpeg|mp3|mpeg3)$/.test(type) ? "audio/mpeg" : "";
  };

  // configFor returns the decoder's configuration for audio like frame.
  // An AAC stream with spectral band replication (SBR) has half its
  // sample rate in its ADTS headers, which do not name SBR, and without
  // it the treble is lost. So SBR is assumed for low rates, and
  // parametric stereo with it for one channel, by an AudioSpecificConfig
  // (ISO/IEC 14496-3) that signals them. Audio without them sounds the
  // same decoded that way.
  const configFor = (type, frame) => {
    if (type !== "audio/aac") {
      return { codec: "mp3", sampleRate: frame.rate, numberOfChannels: frame.channels };
    }
    const [a, b] = frame.config;
    const rateIndex = ((a & 7) << 1) | (b >> 7);
    if (a >> 3 !== 2 || frame.rate > 24000 || rateIndex < 3) {
      return { codec: "mp4a.40." + (a >> 3), sampleRate: frame.rate, numberOfChannels: frame.channels, description: new Uint8Array(frame.config) };
    }
    const mono = frame.channels === 1;
    const object = mono ? 29 : 5;
    // Object type, rate, channels, the rate with SBR, whose index is 3
    // lower, object type 2 below it, and 7 bits of zeros.
    const bits = (object * 2 ** 27) + rateIndex * 2 ** 23 + ((b >> 3) & 15) * 2 ** 19 + (rateIndex - 3) * 2 ** 15 + 2 * 2 ** 10;
    const description = new Uint8Array(4);
    new DataView(description.buffer).setUint32(0, bits);
    return { codec: "mp4a.40." + object, sampleRate: 2 * frame.rate, numberOfChannels: mono ? 2 : frame.channels, description };
  };

  let context = null;
  let volume = null;
  let output = null;
  let level = 1;
  // voice is what plays now, or null.
  let voice = null;

  // wake makes the sound go on after the browser held it, as during a
  // phone call.
  const wake = () => {
    if (voice) {
      if (context.state !== "running") {
        context.resume().catch(() => {});
      }
      if (output.paused) {
        output.play().catch(() => {});
      }
    }
  };

  // open makes ready to play audio of rate samples a second, and returns
  // a promise that is kept once the browser allows it. It must be called
  // while the browser handles a press.
  const open = (rate) => {
    if (!context) {
      let wanted = rate || 44100;
      while (wanted < 32000) {
        wanted *= 2; // As SBR does.
      }
      // At the stream's own rate, the blocks join without a click.
      context = new AudioContext({ sampleRate: wanted });
      volume = context.createGain();
      volume.gain.value = level;
      const stream = context.createMediaStreamDestination();
      volume.connect(stream);
      output = new Audio();
      output.srcObject = stream.stream;
      document.addEventListener("visibilitychange", () => {
        if (!document.hidden) {
          wake();
        }
      });
    }
    if (navigator.audioSession) {
      navigator.audioSession.type = "playback";
    }
    context.resume().catch(() => {});
    return output.play();
  };

  // setLevel sets the volume, from 0 to 1.
  const setLevel = (to) => {
    level = to;
    if (volume) {
      volume.gain.setTargetAtTime(to, context.currentTime, 0.015);
    }
  };

  // play returns a voice that plays the bytes of type given to its
  // append, one after the other, in place of the voice before. It calls
  // these functions of on: playing when sound starts, waiting when it
  // runs out, ended when it has all been played after finish, error when
  // it cannot be decoded, and tick four times a second.
  const play = (type, on) => {
    if (voice) {
      voice.stop();
    }
    const split = mp4.splitter(type);
    const node = context.createGain();
    node.connect(volume);
    let decoder = null;
    let needs = "";
    let errors = 0;
    let time = 0;
    // given and placed are the seconds of audio given to the decoder and
    // to Web Audio. block gathers decoded sound, and held the blocks that
    // wait until there are heldSeconds enough to start.
    let given = 0;
    let placed = 0;
    let block = null;
    let held = [];
    let heldSeconds = 0;
    // flowing says that sound is placed as it comes, without a gap. The
    // next block starts count samples of countRate after base.
    let flowing = false;
    let base = 0;
    let count = 0;
    let countRate = 0;
    let finished = false;
    let stopped = false;

    const next = () => base + (countRate ? count / countRate : 0);
    const place = (buffer) => {
      if (buffer.sampleRate !== countRate) {
        base = next();
        count = 0;
        countRate = buffer.sampleRate;
      }
      const source = context.createBufferSource();
      source.buffer = buffer;
      source.connect(node);
      source.start(next());
      count += buffer.length;
      placed += buffer.duration;
    };
    const flow = () => {
      flowing = true;
      base = Math.ceil((context.currentTime + 0.05) * context.sampleRate) / context.sampleRate;
      count = 0;
      held.forEach(place);
      held = [];
      heldSeconds = 0;
      on.playing();
    };
    // seal passes the block gathered so far on.
    const seal = () => {
      if (!block) {
        return;
      }
      const buffer = context.createBuffer(block.channels, block.length, block.rate);
      let at = 0;
      for (const planes of block.parts) {
        planes.forEach((samples, channel) => buffer.copyToChannel(samples, channel, at));
        at += planes[0].length;
      }
      block = null;
      if (flowing && context.currentTime < next()) {
        place(buffer);
        return;
      }
      held.push(buffer);
      heldSeconds += buffer.duration;
    };
    const take = (audio) => {
      if (stopped) {
        audio.close();
        return;
      }
      errors = 0;
      const { numberOfChannels: channels, sampleRate: rate, numberOfFrames: length } = audio;
      if (block && (block.channels !== channels || block.rate !== rate)) {
        seal();
      }
      block = block || { channels, rate, length: 0, parts: [] };
      const planes = [];
      for (let planeIndex = 0; planeIndex < channels; planeIndex++) {
        const samples = new Float32Array(length);
        audio.copyTo(samples, { planeIndex, format: "f32-planar" });
        planes.push(samples);
      }
      audio.close();
      block.parts.push(planes);
      block.length += length;
      if (block.length >= blockSeconds * rate) {
        seal();
        step();
      }
    };
    const decode = (frame) => {
      const wants = [frame.rate, frame.channels, ...frame.config].join(" ");
      if (!decoder || decoder.state === "closed") {
        const made = new AudioDecoder({
          output: take,
          error: (err) => {
            if (!stopped && made === decoder && ++errors > maxErrors) {
              on.error(err);
            }
          },
        });
        decoder = made;
        needs = "";
      }
      if (wants !== needs) {
        decoder.configure(configFor(type, frame));
        needs = wants;
      }
      decoder.decode(new EncodedAudioChunk({ type: "key", timestamp: Math.round(time * 1e6), data: frame.data }));
      time += frame.samples / frame.rate;
      given += frame.samples / frame.rate;
    };

    const mine = {
      // append plays bytes after what was given before.
      append: (bytes) => {
        for (const frame of split(bytes)) {
          if (!stopped) {
            decode(frame);
          }
        }
      },
      // end and now are the times, in seconds of audio since the start,
      // up to which audio was given and played.
      end: () => given,
      now: () => (flowing ? placed - Math.max(0, next() - context.currentTime) : placed),
      // finish says that no more comes.
      finish: () => {
        const done = () => {
          finished = true;
          seal();
        };
        if (decoder && decoder.state === "configured") {
          decoder.flush().then(done, done);
        } else {
          done();
        }
      },
      stop: () => {
        if (stopped) {
          return;
        }
        stopped = true;
        window.clearInterval(timer);
        node.disconnect();
        if (decoder && decoder.state !== "closed") {
          decoder.close();
        }
        if (voice === mine) {
          voice = null;
        }
      },
    };
    // step starts the sound once there is enough of it, and notices when
    // it has run out. Nothing plays until the browser runs the context,
    // which may take it a moment.
    const step = () => {
      if (stopped || context.state !== "running") {
        return;
      }
      const ready = held.length > 0 && (finished || heldSeconds >= leadSeconds);
      if (flowing && context.currentTime >= next()) {
        flowing = false;
        if (!ready && !finished) {
          on.waiting();
        }
      }
      if (!flowing && ready) {
        flow();
      } else if (!flowing && finished) {
        mine.stop();
        on.ended();
      }
    };
    const timer = window.setInterval(() => {
      step();
      if (!stopped && on.tick) {
        on.tick();
      }
    }, 250);
    voice = mine;
    return mine;
  };

  // rest ends what plays and gives the sound back to other apps. The
  // next audio needs open again.
  const rest = () => {
    if (voice) {
      voice.stop();
    }
    if (output) {
      output.pause();
      context.suspend().catch(() => {});
    }
  };

  return {
    kindOf,
    open,
    play,
    rest,
    setLevel,
    // plays says whether contentType is to be played this way.
    plays: (contentType) => usable.has(kindOf(contentType)),
    // refuse leaves contentType to the browser from now on.
    refuse: (contentType) => usable.delete(kindOf(contentType)),
  };
})();
