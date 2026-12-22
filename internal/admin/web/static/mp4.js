// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// mp4 puts MP3 and AAC frames in fragmented MP4 (ISO/IEC 14496-12 and
// 14496-14), for browsers whose Media Source Extensions take these
// formats only that way, and finds these frames for decoded.js. The
// coded audio stays as it is. The server serves this file, decoded.js
// and skywave.js as one script.
const mp4 = (() => {
  "use strict";

  // types holds, for each type of packed audio, the type of the same
  // audio in MP4. An AAC stream with spectral band replication does not
  // say so in its ADTS headers, so it goes by this type too.
  const types = {
    "audio/mpeg": 'audio/mp4; codecs="mp3"',
    "audio/aac": 'audio/mp4; codecs="mp4a.40.2"',
  };

  // Tables of ISO/IEC 11172-3 and 13818-3: kbit/s by layer and bitrate
  // index, for MPEG-1 and for the lower sample rates, and the sample
  // rates of MPEG-1 by their index. Index 0 is the free format, whose
  // frames do not say how long they are.
  const bitrates1 = [
    null,
    [0, 32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448],
    [0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384],
    [0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320],
  ];
  const low = [0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160];
  const bitrates2 = [
    null,
    [0, 32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256],
    low,
    low,
  ];
  const mpegRates = [44100, 48000, 32000];

  // The sample rates of AAC by their index, and the channels of each
  // channel configuration. Configuration 0 leaves them to the audio.
  const aacRates = [96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350];
  const aacChannels = [2, 1, 2, 3, 4, 5, 6, 8];

  // mpegFrame returns the MPEG audio frame that starts at at in data, or
  // null when none does. A frame has its length in bytes, the offset of
  // its audio from its start, how many samples it codes, and what its
  // decoder needs: the sample rate, the channels, the MP4 object type
  // and, for AAC, the AudioSpecificConfig.
  const mpegFrame = (data, at) => {
    if (at + 4 > data.length || data[at] !== 0xff || (data[at + 1] & 0xe0) !== 0xe0) {
      return null;
    }
    const version = (data[at + 1] >> 3) & 3; // 3 is MPEG-1, 2 MPEG-2 and 0 MPEG 2.5.
    const layer = 4 - ((data[at + 1] >> 1) & 3);
    const rateIndex = (data[at + 2] >> 2) & 3;
    if (version === 1 || layer === 4 || rateIndex === 3) {
      return null;
    }
    const first = version === 3;
    const bitrate = (first ? bitrates1 : bitrates2)[layer][data[at + 2] >> 4] * 1000;
    if (!bitrate) {
      return null;
    }
    const rate = mpegRates[rateIndex] / (first ? 1 : version === 2 ? 2 : 4);
    const padding = (data[at + 2] >> 1) & 1;
    const samples = layer === 1 ? 384 : layer === 3 && !first ? 576 : 1152;
    const length = layer === 1
      ? (Math.floor(12 * bitrate / rate) + padding) * 4
      : Math.floor(samples / 8 * bitrate / rate) + padding;
    return {
      length,
      audio: 0,
      samples,
      rate,
      channels: data[at + 3] >> 6 === 3 ? 1 : 2,
      object: first ? 0x6b : 0x69,
      config: [],
    };
  };

  // aacFrame returns the ADTS frame that starts at at in data, as
  // mpegFrame does. Its header is not part of its audio in MP4.
  const aacFrame = (data, at) => {
    if (at + 7 > data.length || data[at] !== 0xff || (data[at + 1] & 0xf6) !== 0xf0) {
      return null;
    }
    const audio = data[at + 1] & 1 ? 7 : 9;
    const profile = data[at + 2] >> 6;
    const rateIndex = (data[at + 2] >> 2) & 15;
    const channels = ((data[at + 2] & 1) << 2) | (data[at + 3] >> 6);
    const length = ((data[at + 3] & 3) << 11) | (data[at + 4] << 3) | (data[at + 5] >> 5);
    if (rateIndex >= aacRates.length || length < audio) {
      return null;
    }
    if (data[at + 6] & 3) {
      // Only decoding the audio would tell where each block starts.
      throw new Error("The stream's AAC frames hold several blocks each, which this browser cannot play.");
    }
    return {
      length,
      audio,
      samples: 1024,
      rate: aacRates[rateIndex],
      channels: aacChannels[channels],
      object: 0x40,
      config: [((profile + 1) << 3) | (rateIndex >> 1), ((rateIndex & 1) << 7) | (channels << 3)],
    };
  };

  // tagLength returns the length of the ID3v2 tag that starts at at in
  // data, or 0 when none does.
  const tagLength = (data, at) => {
    if (at + 10 > data.length || data[at] !== 0x49 || data[at + 1] !== 0x44 || data[at + 2] !== 0x33) {
      return 0;
    }
    const size = (data[at + 6] << 21) | (data[at + 7] << 14) | (data[at + 8] << 7) | data[at + 9];
    return 10 + size + (data[at + 5] & 0x10 ? 10 : 0);
  };

  const u16 = (n) => [(n >> 8) & 255, n & 255];
  const u32 = (n) => [...u16(n >>> 16), ...u16(n)];
  const u64 = (n) => [...u32(Math.floor(n / 2 ** 32)), ...u32(n % 2 ** 32)];
  const zeros = (n) => new Array(n).fill(0);
  const text = (s) => Array.from(s, (c) => c.charCodeAt(0));

  // box returns the box named name that holds parts, each an array of
  // bytes.
  const box = (name, ...parts) => {
    const body = parts.flat();
    return [...u32(8 + body.length), ...text(name), ...body];
  };

  // descriptor returns an MPEG-4 descriptor (ISO/IEC 14496-1), which is
  // always shorter than 128 bytes here.
  const descriptor = (tag, ...parts) => {
    const body = parts.flat();
    return [tag, body.length, ...body];
  };

  const matrix = [0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000].flatMap(u32);

  // initSegment returns the initialization segment for audio like
  // frame: one audio track whose timescale is the sample rate.
  const initSegment = (frame) => {
    const esds = descriptor(3, u16(1), [0],
      descriptor(4, [frame.object, 0x15], zeros(11),
        frame.config.length ? descriptor(5, frame.config) : []),
      descriptor(6, [2]));
    const entry = box("mp4a", zeros(6), u16(1), zeros(8), u16(frame.channels), u16(16), zeros(4),
      u16(frame.rate <= 0xffff ? frame.rate : 0), u16(0), box("esds", zeros(4), esds));
    const tables = box("stbl",
      box("stsd", zeros(4), u32(1), entry),
      box("stts", zeros(8)), box("stsc", zeros(8)), box("stsz", zeros(12)), box("stco", zeros(8)));
    const media = box("mdia",
      box("mdhd", zeros(12), u32(frame.rate), u32(0), u16(0x55c4), u16(0)),
      box("hdlr", zeros(8), text("soun"), zeros(12), text("Skywave\0")),
      box("minf",
        box("smhd", zeros(8)),
        box("dinf", box("dref", zeros(4), u32(1), box("url ", u32(1)))),
        tables));
    return [
      ...box("ftyp", text("iso6"), u32(0), text("iso6isommp41")),
      ...box("moov",
        box("mvhd", zeros(12), u32(frame.rate), u32(0), u32(0x10000), u16(0x100), zeros(10), matrix, zeros(24), u32(2)),
        box("trak",
          box("tkhd", u32(3), zeros(8), u32(1), zeros(20), u16(0x100), u16(0), matrix, zeros(8)),
          media),
        box("mvex", box("trex", zeros(4), u32(1), u32(1), zeros(12)))),
    ];
  };

  // fragmentHead returns what goes before the audio of frames in their
  // media segment, the fragment numbered sequence, whose first sample
  // plays at time.
  const fragmentHead = (frames, sequence, time) => {
    const moof = (offset) => box("moof",
      box("mfhd", zeros(4), u32(sequence)),
      box("traf",
        box("tfhd", u32(0x20000), u32(1)), // Offsets count from the moof.
        box("tfdt", u32(0x1000000), u64(time)),
        box("trun", u32(0x301), u32(frames.length), u32(offset),
          frames.flatMap((f) => [...u32(f.samples), ...u32(f.length - f.audio)]))));
    const size = 8 + frames.reduce((sum, f) => sum + f.length - f.audio, 0);
    return [...moof(moof(0).length + 8), ...u32(size), ...text("mdat")];
  };

  // join returns parts, arrays of bytes, as one Uint8Array.
  const join = (parts) => {
    const out = new Uint8Array(parts.reduce((sum, p) => sum + p.length, 0));
    let at = 0;
    for (const p of parts) {
      out.set(p, at);
      at += p.length;
    }
    return out;
  };

  // packer returns a function that takes the segments of packed audio of
  // type, one after the other, and returns each in MP4. An
  // initialization segment goes before the first fragment and before
  // each change of what the decoder needs. ID3 tags are left out, as is
  // anything else that is not a whole frame.
  const packer = (type) => {
    const frameAt = type === "audio/aac" ? aacFrame : mpegFrame;
    let current = null;
    let sequence = 0;
    let time = 0;
    return (segment) => {
      const data = new Uint8Array(segment);
      const out = [];
      let frames = [];
      const flush = () => {
        if (frames.length > 0) {
          out.push(fragmentHead(frames, ++sequence, time));
          out.push(...frames.map((f) => data.subarray(f.at + f.audio, f.at + f.length)));
          time += frames.reduce((sum, f) => sum + f.samples, 0);
          frames = [];
        }
      };
      for (let at = 0; at < data.length;) {
        const tag = tagLength(data, at);
        if (tag > 0) {
          at += tag;
          continue;
        }
        const frame = frameAt(data, at);
        if (!frame || at + frame.length > data.length) {
          at++;
          continue;
        }
        const needs = [frame.object, frame.rate, frame.channels, ...frame.config].join(" ");
        if (!current || needs !== current.needs) {
          flush();
          time = current ? Math.round(time * frame.rate / current.rate) : 0;
          current = { needs, rate: frame.rate };
          out.push(initSegment(frame));
        }
        frames.push(Object.assign(frame, { at }));
        at += frame.length;
      }
      flush();
      return join(out);
    };
  };

  // splitter returns a function that takes the bytes of an MP3 or ADTS
  // stream of type, in pieces of any size, and returns the frames that
  // each piece completes, with their data as MP4 would hold it. ID3 tags
  // are left out, as is anything else that is not a whole frame.
  const splitter = (type) => {
    const frameAt = type === "audio/aac" ? aacFrame : mpegFrame;
    let rest = new Uint8Array(0);
    let skip = 0;
    return (bytes) => {
      const data = join([rest, bytes]);
      const frames = [];
      let at = 0;
      // Every header fits in 10 bytes.
      while (at + 10 <= data.length || (skip > 0 && at < data.length)) {
        skip = skip || tagLength(data, at);
        if (skip > 0) {
          const now = Math.min(skip, data.length - at);
          skip -= now;
          at += now;
          continue;
        }
        const frame = frameAt(data, at);
        if (!frame) {
          at++;
          continue;
        }
        if (at + frame.length > data.length) {
          break;
        }
        frames.push(Object.assign(frame, { data: data.slice(at + frame.audio, at + frame.length) }));
        at += frame.length;
      }
      rest = data.slice(at);
      return frames;
    };
  };

  return { types, packer, splitter };
})();
