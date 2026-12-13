// Tektifin Tier 2 Engine — Pure-JS Matroska (MKV/WebM) EBML Demuxer -> fMP4 (ISO BMFF) Live MSE Remuxer Worker
// Zero server CPU, zero server transcoding, zero extra network requests:
// - Streams directly from the WebDAV edge via CORS HTTP Range (with seamless server proxy fallback)
// - Parses SeekHead + Cues for instant keyframe seeking on multi-GB MKVs
// - Remuxes H.264 (avc1), HEVC (hvc1), AV1 (av01), VP9 (vp09) + AAC (mp4a), Opus, native AC3/EAC3/FLAC into fMP4
// - Emits raw AC3/EAC3/DTS/FLAC packets for Tier 3 browser WASM audio decoding when MSE lacks native codec support
// - Extracts live embedded S_TEXT/UTF8 (SRT) and S_TEXT/ASS/SSA subtitle cues from the same byte stream!

'use strict';

// ============================================================
// EBML Element IDs
// ============================================================
const ID_EBML            = 0x1A45DFA3;
const ID_SEGMENT         = 0x18538067;
const ID_SEEK_HEAD       = 0x114D9B74;
const ID_SEEK            = 0x4DBB;
const ID_SEEK_ID         = 0x53AB;
const ID_SEEK_POS        = 0x53AC;
const ID_INFO            = 0x1549A966;
const ID_TIMECODE_SCALE  = 0x2AD7B1;
const ID_DURATION        = 0x4489;
const ID_TRACKS          = 0x1654AE6B;
const ID_TRACK_ENTRY     = 0xAE;
const ID_TRACK_NUMBER    = 0xD7;
const ID_TRACK_TYPE      = 0x83;
const ID_FLAG_DEFAULT    = 0x88;
const ID_FLAG_FORCED     = 0x55AA;
const ID_DEFAULT_DUR     = 0x23E383;
const ID_NAME            = 0x536E;
const ID_LANGUAGE        = 0x22B59C;
const ID_LANGUAGE_IETF   = 0x22B59D;
const ID_CODEC_ID        = 0x86;
const ID_CODEC_PRIVATE   = 0x63A2;
const ID_CODEC_DELAY     = 0x56AA;
const ID_SEEK_PREROLL    = 0x56BB;
const ID_CONTENT_ENCS    = 0x6D80;
const ID_CONTENT_ENC     = 0x6240;
const ID_CONTENT_COMP    = 0x5034;
const ID_COMP_ALGO       = 0x4254;
const ID_COMP_SETTINGS   = 0x4255;
const ID_VIDEO           = 0xE0;
const ID_PIXEL_WIDTH     = 0xB0;
const ID_PIXEL_HEIGHT    = 0xBA;
const ID_DISPLAY_WIDTH   = 0x54B0;
const ID_DISPLAY_HEIGHT  = 0x54BA;
const ID_AUDIO           = 0xE1;
const ID_SAMPLE_FREQ     = 0xB5;
const ID_OUT_SAMPLE_FREQ = 0x78B5;
const ID_CHANNELS        = 0x9F;
const ID_BIT_DEPTH       = 0x6264;
const ID_CUES            = 0x1C53BB6B;
const ID_CUE_POINT       = 0xBB;
const ID_CUE_TIME        = 0xB3;
const ID_CUE_TRACK_POS   = 0xB7;
const ID_CUE_TRACK       = 0xF7;
const ID_CUE_CLUSTER_POS = 0xF1;
const ID_CLUSTER         = 0x1F43B675;
const ID_CLUSTER_TIME    = 0xE7;
const ID_SIMPLE_BLOCK    = 0xA3;
const ID_BLOCK_GROUP     = 0xA0;
const ID_BLOCK           = 0xA1;
const ID_BLOCK_DURATION  = 0x9B;
const ID_REF_BLOCK       = 0xFB;

const textDecoder = new TextDecoder('utf-8');

// Verified FFmpeg 48kHz stereo -77.5dB whisper-silent AAC-LC frame (1024 samples = 21.333ms, ASC=[0x11,0x90]).
// Attached as a companion MSE audio track ONLY when Tier 3 WASM WebAudio handles Dolby E-AC-3/AC-3 so
// Firefox Mobile / Chrome Android / iOS Safari see an audible <video> and hold OS FLAG_KEEP_SCREEN_ON
// even over plain HTTP!
const KEEPALIVE_AAC_FRAME = new Uint8Array([
  33,21,147,210,89,74,170,170,223,63,63,175,90,151,36,146,0,144,144,144,153,166,154,105,
  166,193,82,170,89,101,150,89,101,150,89,101,150,89,101,150,89,101,150,89,101,150,89,94,
  134,202,85,85,86,249,249,253,122,212,185,36,144,0,0,0,0,0,112
]);
const KEEPALIVE_AAC_TRACK = {
  codecId: 'A_AAC/MPEG4/LC',
  codecPrivate: new Uint8Array([0x11, 0x90]),
  sampleRate: 48000,
  channels: 2,
  bitDepth: 16,
};

// ============================================================
// EBML Low-level Readers
// ============================================================
function readVintId(buf, pos, end) {
  if (pos >= end) return null;
  const first = buf[pos];
  if (first === 0) return null;
  let len = 1;
  let mask = 0x80;
  while (len <= 4 && (first & mask) === 0) {
    mask >>= 1;
    len++;
  }
  if (len > 4 || pos + len > end) return null;
  let id = 0;
  for (let i = 0; i < len; i++) {
    id = id * 256 + buf[pos + i];
  }
  return { id, len };
}

function readVintSize(buf, pos, end) {
  if (pos >= end) return null;
  const first = buf[pos];
  if (first === 0) return null;
  let len = 1;
  let mask = 0x80;
  while (len <= 8 && (first & mask) === 0) {
    mask >>= 1;
    len++;
  }
  if (len > 8 || pos + len > end) return null;
  let val = first & (mask - 1);
  let allOnes = (val === mask - 1);
  for (let i = 1; i < len; i++) {
    const b = buf[pos + i];
    val = val * 256 + b;
    if (b !== 0xFF) allOnes = false;
  }
  return { size: allOnes ? -1 : val, len, unknown: allOnes };
}

function readSignedVint(buf, pos, end) {
  const r = readVintSize(buf, pos, end);
  if (!r) return null;
  // Matroska EBML signed VINT bias: 2^(7*len - 1) - 1
  const bias = Math.pow(2, 7 * r.len - 1) - 1;
  return { val: r.size - bias, len: r.len };
}

function readUint(buf, pos, len) {
  let v = 0;
  for (let i = 0; i < len; i++) v = v * 256 + buf[pos + i];
  return v;
}

function readFloat(buf, pos, len) {
  const dv = new DataView(buf.buffer, buf.byteOffset + pos, len);
  if (len === 4) return dv.getFloat32(0, false);
  if (len === 8) return dv.getFloat64(0, false);
  return 0;
}

function readStr(buf, pos, len) {
  let end = pos + len;
  while (end > pos && buf[end - 1] === 0) end--;
  return textDecoder.decode(buf.subarray(pos, end));
}

// ============================================================
// Range Fetcher (Direct Signed CORS -> Automatic Server Proxy Fallback)
// ============================================================
class RangeFetcher {
  constructor(directUrl, proxyUrl, fileSize) {
    this.directUrl = directUrl || '';
    this.proxyUrl = proxyUrl || '';
    this.activeUrl = this.directUrl || this.proxyUrl;
    this.route = this.directUrl ? 'direct-signed' : 'server-proxy';
    this.fileSize = fileSize || 0;
    this.fellBack = false;
  }

  async fetchRange(start, endInclusive, signal) {
    if (this.fileSize > 0 && endInclusive >= this.fileSize) {
      endInclusive = this.fileSize - 1;
    }
    if (endInclusive < start) return new Uint8Array(0);
    const headers = { Range: 'bytes=' + start + '-' + endInclusive };

    const tryFetch = async (url) => {
      const resp = await fetch(url, { headers, signal, mode: 'cors', credentials: 'omit' });
      if (!resp.ok && resp.status !== 206) {
        throw new Error('HTTP ' + resp.status);
      }
      const cr = resp.headers.get('Content-Range');
      if (cr) {
        const m = cr.match(/bytes\s+(\d+)-(\d+)\/(\d+|\*)/i);
        if (m && m[3] !== '*') {
          const total = parseInt(m[3], 10);
          if (total > 0) this.fileSize = total;
        }
      } else if (!this.fileSize) {
        const cl = parseInt(resp.headers.get('Content-Length') || '0', 10);
        if (cl > 0 && resp.status === 200) this.fileSize = cl;
      }
      const ab = await resp.arrayBuffer();
      return new Uint8Array(ab);
    };

    try {
      return await tryFetch(this.activeUrl);
    } catch (err) {
      if (signal && signal.aborted) throw err;
      if (!this.fellBack && this.proxyUrl && this.activeUrl !== this.proxyUrl) {
        this.fellBack = true;
        this.activeUrl = this.proxyUrl;
        this.route = 'server-proxy';
        postMessage({ type: 'route', route: this.route, note: 'Direct CORS unavailable, switched to the server proxy' });
        return await tryFetch(this.proxyUrl);
      }
      throw err;
    }
  }
}

// ============================================================
// ISO BMFF (fMP4) Box Helpers
// ============================================================
function concatBytes(arrs) {
  let total = 0;
  for (let i = 0; i < arrs.length; i++) total += arrs[i].byteLength;
  const out = new Uint8Array(total);
  let off = 0;
  for (let i = 0; i < arrs.length; i++) {
    out.set(arrs[i], off);
    off += arrs[i].byteLength;
  }
  return out;
}

function box(type, ...parts) {
  let size = 8;
  for (let i = 0; i < parts.length; i++) size += parts[i].byteLength;
  const out = new Uint8Array(size);
  const dv = new DataView(out.buffer);
  dv.setUint32(0, size, false);
  out[4] = type.charCodeAt(0);
  out[5] = type.charCodeAt(1);
  out[6] = type.charCodeAt(2);
  out[7] = type.charCodeAt(3);
  let off = 8;
  for (let i = 0; i < parts.length; i++) {
    out.set(parts[i], off);
    off += parts[i].byteLength;
  }
  return out;
}

function fullBox(type, version, flags, ...parts) {
  const hdr = new Uint8Array(4);
  hdr[0] = version & 0xFF;
  hdr[1] = (flags >> 16) & 0xFF;
  hdr[2] = (flags >> 8) & 0xFF;
  hdr[3] = flags & 0xFF;
  return box(type, hdr, ...parts);
}

function u32Bytes(n) {
  const b = new Uint8Array(4);
  new DataView(b.buffer).setUint32(0, n >>> 0, false);
  return b;
}

function u64Bytes(n) {
  const b = new Uint8Array(8);
  const dv = new DataView(b.buffer);
  const hi = Math.floor(n / 4294967296);
  const lo = n >>> 0;
  dv.setUint32(0, hi >>> 0, false);
  dv.setUint32(4, lo, false);
  return b;
}

function asciiBytes(s) {
  const b = new Uint8Array(s.length);
  for (let i = 0; i < s.length; i++) b[i] = s.charCodeAt(i);
  return b;
}

function hex2(n) {
  return (n & 0xFF).toString(16).toUpperCase().padStart(2, '0');
}

// ============================================================
// Codec String & MP4 Init Segment Builders
// ============================================================
function buildAvcCodecString(cp) {
  if (cp && cp.length >= 4) {
    return 'avc1.' + hex2(cp[1]) + hex2(cp[2]) + hex2(cp[3]);
  }
  return 'avc1.640028';
}

function reverseBits32(v) {
  let r = 0;
  for (let i = 0; i < 32; i++) {
    r = (r << 1) | ((v >>> i) & 1);
  }
  return r >>> 0;
}

function buildHevcCodecString(cp, boxTag) {
  const tag = boxTag || 'hvc1';
  if (!cp || cp.length < 13) return tag + '.1.6.L120.90';
  const profileSpace = (cp[1] >> 6) & 0x03;
  const tierFlag = (cp[1] >> 5) & 0x01;
  const profileIdc = cp[1] & 0x1F;
  const dv = new DataView(cp.buffer, cp.byteOffset, cp.byteLength);
  const compat = reverseBits32(dv.getUint32(2, false));
  const levelIdc = cp[12];
  const spaceStr = ['', 'A', 'B', 'C'][profileSpace] || '';
  const tierChar = tierFlag ? 'H' : 'L';
  const constraints = [];
  for (let i = 6; i < 12; i++) constraints.push(cp[i]);
  while (constraints.length > 1 && constraints[constraints.length - 1] === 0) constraints.pop();
  const cHex = constraints.map((x) => x.toString(16).toUpperCase()).join('.');
  return tag + '.' + spaceStr + profileIdc + '.' + compat.toString(16).toUpperCase() + '.' + tierChar + levelIdc + '.' + cHex;
}

function buildAv1CodecString(cp) {
  if (!cp || cp.length < 4) return 'av01.0.08M.08';
  const seqProfile = (cp[1] >> 5) & 0x07;
  const seqLevel = cp[1] & 0x1F;
  const seqTier = (cp[2] >> 7) & 0x01;
  const highBit = (cp[2] >> 6) & 0x01;
  const twelveBit = (cp[2] >> 5) & 0x01;
  const bitDepth = highBit ? (twelveBit ? 12 : 10) : 8;
  return 'av01.' + seqProfile + '.' + String(seqLevel).padStart(2, '0') + (seqTier ? 'H' : 'M') + '.' + String(bitDepth).padStart(2, '0');
}

const AAC_RATES = [96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350];

function synthesizeAacConfig(track) {
  let objType = 2; // AAC-LC
  if ((track.codecId || '').includes('MAIN')) objType = 1;
  else if ((track.codecId || '').includes('SSR')) objType = 3;
  const sr = Math.round(track.sampleRate || 48000);
  let srIdx = AAC_RATES.indexOf(sr);
  if (srIdx < 0) srIdx = 3; // 48000
  const ch = Math.min(7, Math.max(1, track.channels || 2));
  const b0 = (objType << 3) | ((srIdx >> 1) & 0x07);
  const b1 = ((srIdx & 1) << 7) | (ch << 3);
  return new Uint8Array([b0, b1]);
}

function buildEsdsBox(audioSpecificConfig) {
  const asc = audioSpecificConfig && audioSpecificConfig.length ? audioSpecificConfig : new Uint8Array([0x11, 0x90]);
  // DecoderSpecificInfo (tag 0x05)
  const dsi = new Uint8Array(2 + asc.length);
  dsi[0] = 0x05;
  dsi[1] = asc.length;
  dsi.set(asc, 2);

  // DecoderConfigDescriptor (tag 0x04)
  const dcd = new Uint8Array(2 + 13 + dsi.length);
  dcd[0] = 0x04;
  dcd[1] = 13 + dsi.length;
  dcd[2] = 0x40; // MPEG-4 audio
  dcd[3] = 0x15; // audio stream
  dcd[4] = 0x00; dcd[5] = 0x18; dcd[6] = 0x00; // bufferSizeDB
  dcd[7] = 0x00; dcd[8] = 0x03; dcd[9] = 0xE8; dcd[10] = 0x00; // maxBitrate
  dcd[11] = 0x00; dcd[12] = 0x01; dcd[13] = 0xF4; dcd[14] = 0x00; // avgBitrate
  dcd.set(dsi, 15);

  // SLConfigDescriptor (tag 0x06)
  const sl = new Uint8Array([0x06, 0x01, 0x02]);

  // ES_Descriptor (tag 0x03)
  const esd = new Uint8Array(2 + 3 + dcd.length + sl.length);
  esd[0] = 0x03;
  esd[1] = 3 + dcd.length + sl.length;
  esd[2] = 0x00; esd[3] = 0x01; // ES_ID
  esd[4] = 0x00;
  esd.set(dcd, 5);
  esd.set(sl, 5 + dcd.length);

  return fullBox('esds', 0, 0, esd);
}

function buildDopsBox(opusHead, track) {
  // Convert Ogg/Matroska OpusHead ("OpusHead" magic + 11+ bytes) -> ISO BMFF dOps (version 0)
  let channels = track.channels || 2;
  let preSkip = 312;
  let inputRate = Math.round(track.sampleRate || 48000);
  let outputGain = 0;
  let mappingFamily = 0;
  let extraMap = new Uint8Array(0);

  if (opusHead && opusHead.length >= 19 &&
      opusHead[0] === 0x4F && opusHead[1] === 0x70 && opusHead[2] === 0x75 && opusHead[3] === 0x73) {
    const dv = new DataView(opusHead.buffer, opusHead.byteOffset, opusHead.byteLength);
    channels = opusHead[9];
    preSkip = dv.getUint16(10, true);
    inputRate = dv.getUint32(12, true) || 48000;
    outputGain = dv.getInt16(16, true);
    mappingFamily = opusHead[18];
    if (mappingFamily !== 0 && opusHead.length > 19) {
      extraMap = opusHead.subarray(19);
    }
  }
  const body = new Uint8Array(11 + extraMap.length);
  const dv = new DataView(body.buffer);
  body[0] = 0; // Version = 0 in ISOBMFF dOps
  body[1] = channels;
  dv.setUint16(2, preSkip, false);
  dv.setUint32(4, inputRate, false);
  dv.setInt16(8, outputGain, false);
  body[10] = mappingFamily;
  if (extraMap.length) body.set(extraMap, 11);
  return box('dOps', body);
}

function buildDac3Box(firstPacket) {
  // Minimal valid dac3 (3 bytes) parsed from AC-3 sync frame if present
  let fscod = 0, bsid = 8, bsmod = 0, acmod = 7, lfeon = 1, bitRateCode = 15;
  if (firstPacket && firstPacket.length >= 7 && firstPacket[0] === 0x0B && firstPacket[1] === 0x77) {
    fscod = (firstPacket[4] >> 6) & 0x03;
    bitRateCode = (firstPacket[4] & 0x3F) >> 1;
    bsid = (firstPacket[5] >> 3) & 0x1F;
    bsmod = firstPacket[5] & 0x07;
    acmod = (firstPacket[6] >> 5) & 0x07;
    lfeon = 1;
  }
  const val = (fscod << 22) | (bsid << 17) | (bsmod << 14) | (acmod << 11) | (lfeon << 10) | (bitRateCode << 5);
  return box('dac3', new Uint8Array([(val >> 16) & 0xFF, (val >> 8) & 0xFF, val & 0xFF]));
}

function buildDec3Box(track) {
  // Minimal valid dec3 (5 bytes) for E-AC-3 (48kHz, 5.1/2.0)
  const ch = track.channels || 6;
  const acmod = ch >= 6 ? 7 : (ch === 1 ? 1 : 2);
  const lfeon = ch >= 6 ? 1 : 0;
  const dataRate = 384; // kbps
  const b0 = (dataRate >> 5) & 0xFF;
  const b1 = ((dataRate & 0x1F) << 3) | 0; // num_ind_sub = 0 (1 substream)
  const b2 = (0 << 6) | (16 << 1) | 0; // fscod=0 (48k), bsid=16
  const b3 = (0 << 5) | (acmod << 1) | lfeon;
  const b4 = 0; // num_dep_sub = 0
  return box('dec3', new Uint8Array([b0, b1, b2, b3, b4]));
}

function buildVideoInitSegment(track, trackId, timescale, hevcTag) {
  const ftyp = box('ftyp', asciiBytes('isom'), u32Bytes(512), asciiBytes('isom'), asciiBytes('iso6'), asciiBytes('mp41'));
  const width = track.width || 1920;
  const height = track.height || 1080;

  // mvhd (v0)
  const mvhdBody = new Uint8Array(96);
  const mvhdDv = new DataView(mvhdBody.buffer);
  mvhdDv.setUint32(8, timescale, false);
  mvhdDv.setUint32(12, 0, false); // duration unknown (fragmented)
  mvhdDv.setUint32(16, 0x00010000, false); // rate 1.0
  mvhdDv.setUint16(20, 0x0100, false); // volume 1.0
  // unity matrix
  mvhdDv.setUint32(32, 0x00010000, false);
  mvhdDv.setUint32(48, 0x00010000, false);
  mvhdDv.setUint32(64, 0x40000000, false);
  mvhdDv.setUint32(92, trackId + 1, false); // next_track_ID
  const mvhd = fullBox('mvhd', 0, 0, mvhdBody);

  // tkhd (v0, flags=3 enabled+in_movie)
  const tkhdBody = new Uint8Array(80);
  const tkhdDv = new DataView(tkhdBody.buffer);
  tkhdDv.setUint32(8, trackId, false);
  tkhdDv.setUint32(36, 0x00010000, false);
  tkhdDv.setUint32(52, 0x00010000, false);
  tkhdDv.setUint32(68, 0x40000000, false);
  tkhdDv.setUint32(72, (width << 16) >>> 0, false);
  tkhdDv.setUint32(76, (height << 16) >>> 0, false);
  const tkhd = fullBox('tkhd', 0, 3, tkhdBody);

  // mdhd (v0)
  const mdhdBody = new Uint8Array(20);
  const mdhdDv = new DataView(mdhdBody.buffer);
  mdhdDv.setUint32(8, timescale, false);
  mdhdDv.setUint16(16, 0x55C4, false); // und
  const mdhd = fullBox('mdhd', 0, 0, mdhdBody);

  // hdlr
  const hdlr = fullBox('hdlr', 0, 0, new Uint8Array(4), asciiBytes('vide'), new Uint8Array(12), asciiBytes('VideoHandler\0'));

  // vmhd
  const vmhd = fullBox('vmhd', 0, 1, new Uint8Array(8));
  const dref = fullBox('dref', 0, 0, u32Bytes(1), fullBox('url ', 0, 1));
  const dinf = box('dinf', dref);

  // VisualSampleEntry
  const vse = new Uint8Array(78);
  const vseDv = new DataView(vse.buffer);
  vseDv.setUint16(6, 1, false); // data_reference_index
  vseDv.setUint16(24, width, false);
  vseDv.setUint16(26, height, false);
  vseDv.setUint32(28, 0x00480000, false); // 72 dpi
  vseDv.setUint32(32, 0x00480000, false);
  vseDv.setUint16(40, 1, false); // frame_count
  vseDv.setUint16(74, 0x0018, false); // depth 24
  vseDv.setInt16(76, -1, false);

  let sampleEntry;
  const cid = track.codecId || '';
  if (cid === 'V_MPEG4/ISO/AVC') {
    const avcc = box('avcC', track.codecPrivate || new Uint8Array(0));
    sampleEntry = box('avc1', vse, avcc);
  } else if (cid === 'V_MPEGH/ISO/HEVC') {
    const hvcc = box('hvcC', track.codecPrivate || new Uint8Array(0));
    sampleEntry = box(hevcTag || 'hvc1', vse, hvcc);
  } else if (cid === 'V_AV1') {
    const av1c = box('av1C', track.codecPrivate && track.codecPrivate.length >= 4
      ? track.codecPrivate
      : new Uint8Array([0x81, 0x08, 0x0C, 0x00]));
    sampleEntry = box('av01', vse, av1c);
  } else if (cid === 'V_VP9') {
    const vpcc = fullBox('vpcC', 1, 0, new Uint8Array([0, 10, 0x80, 1, 1, 1, 0, 0]));
    sampleEntry = box('vp09', vse, vpcc);
  } else {
    throw new Error('Unsupported video codec: ' + cid);
  }

  const stsd = fullBox('stsd', 0, 0, u32Bytes(1), sampleEntry);
  const stts = fullBox('stts', 0, 0, u32Bytes(0));
  const stsc = fullBox('stsc', 0, 0, u32Bytes(0));
  const stsz = fullBox('stsz', 0, 0, u32Bytes(0), u32Bytes(0));
  const stco = fullBox('stco', 0, 0, u32Bytes(0));
  const stbl = box('stbl', stsd, stts, stsc, stsz, stco);
  const minf = box('minf', vmhd, dinf, stbl);
  const mdia = box('mdia', mdhd, hdlr, minf);
  const trak = box('trak', tkhd, mdia);

  // mvex + trex
  const trexBody = new Uint8Array(20);
  const trexDv = new DataView(trexBody.buffer);
  trexDv.setUint32(0, trackId, false);
  trexDv.setUint32(4, 1, false); // default_sample_description_index
  const trex = fullBox('trex', 0, 0, trexBody);
  const mvex = box('mvex', trex);

  const moov = box('moov', mvhd, trak, mvex);
  return concatBytes([ftyp, moov]);
}

function buildAudioInitSegment(track, trackId, timescale, firstPacket) {
  const ftyp = box('ftyp', asciiBytes('isom'), u32Bytes(512), asciiBytes('isom'), asciiBytes('iso6'), asciiBytes('mp41'));
  const sr = Math.round(track.sampleRate || 48000);
  const ch = Math.max(1, track.channels || 2);

  const mvhdBody = new Uint8Array(96);
  const mvhdDv = new DataView(mvhdBody.buffer);
  mvhdDv.setUint32(8, timescale, false);
  mvhdDv.setUint32(16, 0x00010000, false);
  mvhdDv.setUint16(20, 0x0100, false);
  mvhdDv.setUint32(32, 0x00010000, false);
  mvhdDv.setUint32(48, 0x00010000, false);
  mvhdDv.setUint32(64, 0x40000000, false);
  mvhdDv.setUint32(92, trackId + 1, false);
  const mvhd = fullBox('mvhd', 0, 0, mvhdBody);

  const tkhdBody = new Uint8Array(80);
  const tkhdDv = new DataView(tkhdBody.buffer);
  tkhdDv.setUint32(8, trackId, false);
  tkhdDv.setUint16(32, 0x0100, false); // audio volume 1.0
  tkhdDv.setUint32(36, 0x00010000, false);
  tkhdDv.setUint32(52, 0x00010000, false);
  tkhdDv.setUint32(68, 0x40000000, false);
  const tkhd = fullBox('tkhd', 0, 3, tkhdBody);

  const mdhdBody = new Uint8Array(20);
  const mdhdDv = new DataView(mdhdBody.buffer);
  mdhdDv.setUint32(8, timescale, false);
  mdhdDv.setUint16(16, 0x55C4, false);
  const mdhd = fullBox('mdhd', 0, 0, mdhdBody);

  const hdlr = fullBox('hdlr', 0, 0, new Uint8Array(4), asciiBytes('soun'), new Uint8Array(12), asciiBytes('SoundHandler\0'));
  const smhd = fullBox('smhd', 0, 0, new Uint8Array(4));
  const dref = fullBox('dref', 0, 0, u32Bytes(1), fullBox('url ', 0, 1));
  const dinf = box('dinf', dref);

  const ase = new Uint8Array(28);
  const aseDv = new DataView(ase.buffer);
  aseDv.setUint16(6, 1, false);
  aseDv.setUint16(16, ch, false);
  aseDv.setUint16(18, track.bitDepth || 16, false);
  aseDv.setUint32(24, ((sr > 65535 ? 48000 : sr) << 16) >>> 0, false);

  let sampleEntry;
  const cid = track.codecId || '';
  if (cid.startsWith('A_AAC')) {
    const asc = (track.codecPrivate && track.codecPrivate.length >= 2) ? track.codecPrivate : synthesizeAacConfig(track);
    sampleEntry = box('mp4a', ase, buildEsdsBox(asc));
  } else if (cid === 'A_OPUS') {
    aseDv.setUint32(24, (48000 << 16) >>> 0, false);
    sampleEntry = box('Opus', ase, buildDopsBox(track.codecPrivate, track));
  } else if (cid === 'A_AC3') {
    sampleEntry = box('ac-3', ase, buildDac3Box(firstPacket));
  } else if (cid === 'A_EAC3') {
    sampleEntry = box('ec-3', ase, buildDec3Box(track));
  } else if (cid === 'A_FLAC') {
    const dfla = fullBox('dfLa', 0, 0, track.codecPrivate ? track.codecPrivate.subarray(4) : new Uint8Array(0));
    sampleEntry = box('fLaC', ase, dfla);
  } else {
    throw new Error('Unsupported native MSE audio codec: ' + cid);
  }

  const stsd = fullBox('stsd', 0, 0, u32Bytes(1), sampleEntry);
  const stts = fullBox('stts', 0, 0, u32Bytes(0));
  const stsc = fullBox('stsc', 0, 0, u32Bytes(0));
  const stsz = fullBox('stsz', 0, 0, u32Bytes(0), u32Bytes(0));
  const stco = fullBox('stco', 0, 0, u32Bytes(0));
  const stbl = box('stbl', stsd, stts, stsc, stsz, stco);
  const minf = box('minf', smhd, dinf, stbl);
  const mdia = box('mdia', mdhd, hdlr, minf);
  const trak = box('trak', tkhd, mdia);

  const trexBody = new Uint8Array(20);
  const trexDv = new DataView(trexBody.buffer);
  trexDv.setUint32(0, trackId, false);
  trexDv.setUint32(4, 1, false);
  const trex = fullBox('trex', 0, 0, trexBody);
  const mvex = box('mvex', trex);

  const moov = box('moov', mvhd, trak, mvex);
  return concatBytes([ftyp, moov]);
}

// Build an fMP4 media fragment (moof + mdat)
// samples: [{ dts, duration, cts, isKey, data: Uint8Array }]
function buildMediaSegment(seqNum, trackId, baseDecodeTime, samples, isVideo) {
  if (!samples.length) return null;
  const mfhd = fullBox('mfhd', 0, 0, u32Bytes(seqNum));
  // tfhd: flags = 0x020000 (default-base-is-moof)
  const tfhd = fullBox('tfhd', 0, 0x020000, u32Bytes(trackId));
  // tfdt: version 1 (64-bit baseMediaDecodeTime)
  const tfdt = fullBox('tfdt', 1, 0, u64Bytes(Math.max(0, Math.round(baseDecodeTime))));

  // trun: version 1 (signed composition offsets!)
  // Video flags: 0x000F01 (data-offset + duration + size + flags + cts)
  // Audio flags: 0x000301 (data-offset + duration + size)
  const trunFlags = isVideo ? 0x000F01 : 0x000301;
  const perSample = isVideo ? 16 : 8;
  const trunBody = new Uint8Array(8 + samples.length * perSample);
  const dv = new DataView(trunBody.buffer);
  dv.setUint32(0, samples.length, false);
  dv.setInt32(4, 0, false); // placeholder for data_offset

  let totalPayload = 0;
  let off = 8;
  for (let i = 0; i < samples.length; i++) {
    const s = samples[i];
    const dur = Math.max(1, Math.round(s.duration));
    dv.setUint32(off, dur, false); off += 4;
    dv.setUint32(off, s.data.byteLength, false); off += 4;
    if (isVideo) {
      // sample_flags: keyframe = 0x02000000 (depends_on=2), non-key = 0x01010000 (depends_on=1, non_sync=1)
      dv.setUint32(off, s.isKey ? 0x02000000 : 0x01010000, false); off += 4;
      dv.setInt32(off, Math.round(s.cts || 0), false); off += 4;
    }
    totalPayload += s.data.byteLength;
  }

  const trun = fullBox('trun', 1, trunFlags, trunBody);
  const traf = box('traf', tfhd, tfdt, trun);
  const moof = box('moof', mfhd, traf);

  // Patch data_offset inside moof (offset from start of moof to start of mdat payload = moof.byteLength + 8)
  const dataOffset = moof.byteLength + 8;
  const trunPos = moof.byteLength - trun.byteLength;
  new DataView(moof.buffer).setInt32(trunPos + 16, dataOffset, false);

  // Build mdat
  const mdat = new Uint8Array(8 + totalPayload);
  const mdatDv = new DataView(mdat.buffer);
  mdatDv.setUint32(0, mdat.byteLength, false);
  mdat[4] = 0x6D; mdat[5] = 0x64; mdat[6] = 0x61; mdat[7] = 0x74; // 'mdat'
  let p = 8;
  for (let i = 0; i < samples.length; i++) {
    mdat.set(samples[i].data, p);
    p += samples[i].data.byteLength;
  }

  return concatBytes([moof, mdat]);
}

// ============================================================
// Matroska Header / Cues Parsers
// ============================================================
function parseSeekHead(buf, start, end) {
  const map = {};
  let pos = start;
  while (pos < end) {
    const idR = readVintId(buf, pos, end); if (!idR) break; pos += idR.len;
    const szR = readVintSize(buf, pos, end); if (!szR || szR.size < 0) break; pos += szR.len;
    const elEnd = Math.min(end, pos + szR.size);
    if (idR.id === ID_SEEK) {
      let sid = 0, spos = -1;
      let p2 = pos;
      while (p2 < elEnd) {
        const i2 = readVintId(buf, p2, elEnd); if (!i2) break; p2 += i2.len;
        const s2 = readVintSize(buf, p2, elEnd); if (!s2 || s2.size < 0) break; p2 += s2.len;
        if (i2.id === ID_SEEK_ID) sid = readUint(buf, p2, s2.size);
        else if (i2.id === ID_SEEK_POS) spos = readUint(buf, p2, s2.size);
        p2 += s2.size;
      }
      if (sid && spos >= 0) map[sid] = spos;
    }
    pos = elEnd;
  }
  return map;
}

function parseInfo(buf, start, end) {
  const info = { timecodeScale: 1000000, duration: 0 };
  let pos = start;
  while (pos < end) {
    const idR = readVintId(buf, pos, end); if (!idR) break; pos += idR.len;
    const szR = readVintSize(buf, pos, end); if (!szR || szR.size < 0) break; pos += szR.len;
    if (idR.id === ID_TIMECODE_SCALE) info.timecodeScale = readUint(buf, pos, szR.size);
    else if (idR.id === ID_DURATION) info.duration = readFloat(buf, pos, szR.size);
    pos += szR.size;
  }
  info.durationSec = info.duration > 0 ? (info.duration * info.timecodeScale) / 1e9 : 0;
  return info;
}

function parseTracks(buf, start, end) {
  const tracks = [];
  let pos = start;
  while (pos < end) {
    const idR = readVintId(buf, pos, end); if (!idR) break; pos += idR.len;
    const szR = readVintSize(buf, pos, end); if (!szR || szR.size < 0) break; pos += szR.len;
    const elEnd = Math.min(end, pos + szR.size);
    if (idR.id === ID_TRACK_ENTRY) {
      const tr = {
        number: 0, type: 0, codecId: '', codecPrivate: null,
        language: 'und', name: '', isDefault: true, isForced: false,
        defaultDuration: 0, codecDelay: 0, seekPreRoll: 0,
        width: 0, height: 0, sampleRate: 0, channels: 0, bitDepth: 0,
        headerStripBytes: null,
      };
      let p2 = pos;
      while (p2 < elEnd) {
        const i2 = readVintId(buf, p2, elEnd); if (!i2) break; p2 += i2.len;
        const s2 = readVintSize(buf, p2, elEnd); if (!s2 || s2.size < 0) break; p2 += s2.len;
        const subEnd = Math.min(elEnd, p2 + s2.size);
        switch (i2.id) {
          case ID_TRACK_NUMBER: tr.number = readUint(buf, p2, s2.size); break;
          case ID_TRACK_TYPE: tr.type = readUint(buf, p2, s2.size); break;
          case ID_FLAG_DEFAULT: tr.isDefault = readUint(buf, p2, s2.size) !== 0; break;
          case ID_FLAG_FORCED: tr.isForced = readUint(buf, p2, s2.size) !== 0; break;
          case ID_DEFAULT_DUR: tr.defaultDuration = readUint(buf, p2, s2.size); break;
          case ID_CODEC_DELAY: tr.codecDelay = readUint(buf, p2, s2.size); break;
          case ID_SEEK_PREROLL: tr.seekPreRoll = readUint(buf, p2, s2.size); break;
          case ID_NAME: tr.name = readStr(buf, p2, s2.size); break;
          case ID_LANGUAGE: if (tr.language === 'und') tr.language = readStr(buf, p2, s2.size); break;
          case ID_LANGUAGE_IETF: tr.language = readStr(buf, p2, s2.size); break;
          case ID_CODEC_ID: tr.codecId = readStr(buf, p2, s2.size); break;
          case ID_CODEC_PRIVATE: tr.codecPrivate = buf.slice(p2, subEnd); break;
          case ID_VIDEO: {
            let pv = p2;
            while (pv < subEnd) {
              const iv = readVintId(buf, pv, subEnd); if (!iv) break; pv += iv.len;
              const sv = readVintSize(buf, pv, subEnd); if (!sv || sv.size < 0) break; pv += sv.len;
              if (iv.id === ID_PIXEL_WIDTH) tr.width = readUint(buf, pv, sv.size);
              else if (iv.id === ID_PIXEL_HEIGHT) tr.height = readUint(buf, pv, sv.size);
              pv += sv.size;
            }
            break;
          }
          case ID_AUDIO: {
            let pa = p2;
            while (pa < subEnd) {
              const ia = readVintId(buf, pa, subEnd); if (!ia) break; pa += ia.len;
              const sa = readVintSize(buf, pa, subEnd); if (!sa || sa.size < 0) break; pa += sa.len;
              if (ia.id === ID_SAMPLE_FREQ) tr.sampleRate = readFloat(buf, pa, sa.size);
              else if (ia.id === ID_OUT_SAMPLE_FREQ) tr.sampleRate = readFloat(buf, pa, sa.size);
              else if (ia.id === ID_CHANNELS) tr.channels = readUint(buf, pa, sa.size);
              else if (ia.id === ID_BIT_DEPTH) tr.bitDepth = readUint(buf, pa, sa.size);
              pa += sa.size;
            }
            break;
          }
          case ID_CONTENT_ENCS: {
            // Handle Matroska Header Stripping (ContentCompAlgo = 3)
            let pe = p2;
            while (pe < subEnd) {
              const ie = readVintId(buf, pe, subEnd); if (!ie) break; pe += ie.len;
              const se = readVintSize(buf, pe, subEnd); if (!se || se.size < 0) break; pe += se.len;
              const ee = Math.min(subEnd, pe + se.size);
              if (ie.id === ID_CONTENT_ENC) {
                let pc = pe;
                while (pc < ee) {
                  const ic = readVintId(buf, pc, ee); if (!ic) break; pc += ic.len;
                  const sc = readVintSize(buf, pc, ee); if (!sc || sc.size < 0) break; pc += sc.len;
                  const ce = Math.min(ee, pc + sc.size);
                  if (ic.id === ID_CONTENT_COMP) {
                    let algo = 0, settings = null;
                    let pk = pc;
                    while (pk < ce) {
                      const ik = readVintId(buf, pk, ce); if (!ik) break; pk += ik.len;
                      const sk = readVintSize(buf, pk, ce); if (!sk || sk.size < 0) break; pk += sk.len;
                      if (ik.id === ID_COMP_ALGO) algo = readUint(buf, pk, sk.size);
                      else if (ik.id === ID_COMP_SETTINGS) settings = buf.slice(pk, Math.min(ce, pk + sk.size));
                      pk += sk.size;
                    }
                    if (algo === 3 && settings) tr.headerStripBytes = settings;
                  }
                  pc = ce;
                }
              }
              pe = ee;
            }
            break;
          }
        }
        p2 = subEnd;
      }
      if (tr.number > 0) tracks.push(tr);
    }
    pos = elEnd;
  }
  return tracks;
}

function parseCues(buf, start, end, timecodeScale, segmentDataOffset) {
  const cues = [];
  let pos = start;
  while (pos < end) {
    const idR = readVintId(buf, pos, end); if (!idR) break; pos += idR.len;
    const szR = readVintSize(buf, pos, end); if (!szR || szR.size < 0) break; pos += szR.len;
    const elEnd = Math.min(end, pos + szR.size);
    if (idR.id === ID_CUE_POINT) {
      let cueTime = -1;
      let clusterPos = -1;
      let p2 = pos;
      while (p2 < elEnd) {
        const i2 = readVintId(buf, p2, elEnd); if (!i2) break; p2 += i2.len;
        const s2 = readVintSize(buf, p2, elEnd); if (!s2 || s2.size < 0) break; p2 += s2.len;
        const subEnd = Math.min(elEnd, p2 + s2.size);
        if (i2.id === ID_CUE_TIME) {
          cueTime = readUint(buf, p2, s2.size);
        } else if (i2.id === ID_CUE_TRACK_POS) {
          let p3 = p2;
          while (p3 < subEnd) {
            const i3 = readVintId(buf, p3, subEnd); if (!i3) break; p3 += i3.len;
            const s3 = readVintSize(buf, p3, subEnd); if (!s3 || s3.size < 0) break; p3 += s3.len;
            if (i3.id === ID_CUE_CLUSTER_POS && clusterPos < 0) {
              clusterPos = readUint(buf, p3, s3.size);
            }
            p3 += s3.size;
          }
        }
        p2 = subEnd;
      }
      if (cueTime >= 0 && clusterPos >= 0) {
        cues.push({
          timeSec: (cueTime * timecodeScale) / 1e9,
          fileOffset: segmentDataOffset + clusterPos,
        });
      }
    }
    pos = elEnd;
  }
  cues.sort((a, b) => a.timeSec - b.timeSec);
  return cues;
}

// ============================================================
// Matroska Block & Lacing Extractor
// ============================================================
function extractFramesFromBlock(buf, start, end, track) {
  let pos = start;
  const trVint = readVintSize(buf, pos, end);
  if (!trVint) return null;
  pos += trVint.len;
  if (pos + 3 > end) return null;
  const relTime = (buf[pos] << 8) | buf[pos + 1];
  const signedRel = relTime >= 0x8000 ? relTime - 0x10000 : relTime;
  const flags = buf[pos + 2];
  pos += 3;

  const isKey = (flags & 0x80) !== 0;
  const lacing = (flags >> 1) & 0x03;

  let frames = [];
  if (lacing === 0) {
    frames.push(buf.subarray(pos, end));
  } else {
    if (pos >= end) return null;
    const frameCount = buf[pos++] + 1;
    if (lacing === 1) {
      // Xiph lacing
      const sizes = [];
      let sum = 0;
      for (let i = 0; i < frameCount - 1; i++) {
        let s = 0;
        while (pos < end) {
          const b = buf[pos++];
          s += b;
          if (b !== 255) break;
        }
        sizes.push(s);
        sum += s;
      }
      sizes.push(Math.max(0, (end - pos) - sum));
      for (let i = 0; i < sizes.length; i++) {
        const fEnd = Math.min(end, pos + sizes[i]);
        frames.push(buf.subarray(pos, fEnd));
        pos = fEnd;
      }
    } else if (lacing === 2) {
      // Fixed-size lacing
      const each = Math.floor((end - pos) / frameCount);
      for (let i = 0; i < frameCount; i++) {
        frames.push(buf.subarray(pos, pos + each));
        pos += each;
      }
    } else if (lacing === 3) {
      // EBML lacing
      const sizes = [];
      const first = readVintSize(buf, pos, end);
      if (!first) return null;
      pos += first.len;
      let cur = first.size;
      sizes.push(cur);
      let sum = cur;
      for (let i = 1; i < frameCount - 1; i++) {
        const delta = readSignedVint(buf, pos, end);
        if (!delta) break;
        pos += delta.len;
        cur += delta.val;
        sizes.push(cur);
        sum += cur;
      }
      sizes.push(Math.max(0, (end - pos) - sum));
      for (let i = 0; i < sizes.length; i++) {
        const fEnd = Math.min(end, pos + sizes[i]);
        frames.push(buf.subarray(pos, fEnd));
        pos = fEnd;
      }
    }
  }

  // Restore Matroska Header-Stripped prefix bytes if present
  if (track && track.headerStripBytes && track.headerStripBytes.length > 0) {
    const pre = track.headerStripBytes;
    frames = frames.map((f) => {
      const merged = new Uint8Array(pre.length + f.length);
      merged.set(pre, 0);
      merged.set(f, pre.length);
      return merged;
    });
  }

  return { trackNum: trVint.size, relTime: signedRel, isKey, frames };
}

// ============================================================
// Main Worker Session Engine
// ============================================================
class MkvRemuxSession {
  constructor() {
    this.fetcher = null;
    this.abortCtrl = null;
    this.running = false;
    this.paused = false;
    this.pauseResolver = null;

    this.segmentDataOffset = 0;
    this.firstClusterOffset = 0;
    this.info = { timecodeScale: 1000000, durationSec: 0 };
    this.tracks = [];
    this.tracksByNum = new Map();
    this.cues = [];

    this.videoTrack = null;
    this.audioTrack = null;
    this.audioMode = 'none'; // 'mse' | 'wasm' | 'none'
    this.mseAudioSupport = {};
    this.mseVideoSupport = {};

    this.videoTimescale = 90000;
    this.audioTimescale = 48000;
    this.videoSeq = 1;
    this.audioSeq = 1;

    this.videoInitSent = false;
    this.audioInitSent = false;
    this.keepaliveInitSent = false;
    this.lastKeepaliveDts = null;
    this.videoQueue = [];
    this.audioQueue = [];
    this.lastVideoDts = null;
    this.lastAudioDts = null;
    this.lastClusterTimeSec = 0;

    this.readPos = 0;
    this.streamBuf = new Uint8Array(0);
    this.sessionGen = 0;
    this.pendingSeekTarget = null;
  }

  async start(cfg) {
    this.stop();
    this.sessionGen++;
    const gen = this.sessionGen;
    this.abortCtrl = new AbortController();
    this.running = true;
    this.paused = false;
    this.mseAudioSupport = cfg.mseAudioSupport || {};
    this.mseVideoSupport = cfg.mseVideoSupport || {};
    this.fetcher = new RangeFetcher(cfg.directUrl, cfg.proxyUrl, cfg.fileSize || 0);

    try {
      await this.parseHeaders(this.abortCtrl.signal, cfg);
      if (gen !== this.sessionGen) return;

      const startSec = cfg.startTimeSec || 0;
      const startOff = this.resolveSeekOffset(startSec);
      this.readPos = startOff;
      this.streamBuf = new Uint8Array(0);
      this.resetMuxState();

      await this.streamLoop(gen);
    } catch (err) {
      if (gen !== this.sessionGen) return;
      if (err && err.name === 'AbortError') return;
      postMessage({ type: 'error', message: (err && err.message) || String(err) });
    }
  }

  stop() {
    this.running = false;
    this.resumeFetch();
    if (this.abortCtrl) {
      try { this.abortCtrl.abort(); } catch (_) {}
      this.abortCtrl = null;
    }
  }

  setPaused(p) {
    this.paused = !!p;
    if (!this.paused) this.resumeFetch();
  }

  resumeFetch() {
    if (this.pauseResolver) {
      const r = this.pauseResolver;
      this.pauseResolver = null;
      r();
    }
  }

  async waitIfPaused(gen) {
    while (this.paused && this.running && gen === this.sessionGen) {
      await new Promise((res) => { this.pauseResolver = res; });
    }
  }

  resetMuxState() {
    this.videoQueue = [];
    this.audioQueue = [];
    this.lastVideoDts = null;
    this.lastAudioDts = null;
    this.lastKeepaliveDts = null;
    this.waitingVideoKey = true;
  }

  async parseHeaders(signal, cfg) {
    // Fetch initial 512 KiB (covers EBML + SeekHead + Info + Tracks + Chapters on 99.9% of MKVs)
    let head = await this.fetcher.fetchRange(0, 524287, signal);
    if (head.length < 16) throw new Error('Empty or unreadable MKV stream');

    // Verify EBML magic 1A 45 DF A3
    if (head[0] !== 0x1A || head[1] !== 0x45 || head[2] !== 0xDF || head[3] !== 0xA3) {
      throw new Error('Not a valid Matroska/WebM file');
    }

    let pos = 0;
    const ebmlId = readVintId(head, pos, head.length); pos += ebmlId.len;
    const ebmlSz = readVintSize(head, pos, head.length); pos += ebmlSz.len + ebmlSz.size;

    const segId = readVintId(head, pos, head.length);
    if (!segId || segId.id !== ID_SEGMENT) throw new Error('Missing MKV Segment');
    pos += segId.len;
    const segSz = readVintSize(head, pos, head.length);
    pos += segSz.len;
    this.segmentDataOffset = pos;

    let seekMap = {};
    let gotInfo = false;
    let gotTracks = false;
    let cuesOffset = -1;
    let firstCluster = -1;

    const scanHead = (buf, from) => {
      let p = from;
      while (p < buf.length - 8) {
        const idR = readVintId(buf, p, buf.length); if (!idR) break;
        const szR = readVintSize(buf, p + idR.len, buf.length); if (!szR) break;
        const hdrLen = idR.len + szR.len;
        if (idR.id === ID_CLUSTER) {
          if (firstCluster < 0) firstCluster = p;
          break;
        }
        if (szR.size < 0) break;
        const elEnd = p + hdrLen + szR.size;
        if (elEnd > buf.length) return { needMore: elEnd, p };
        if (idR.id === ID_SEEK_HEAD) {
          Object.assign(seekMap, parseSeekHead(buf, p + hdrLen, elEnd));
        } else if (idR.id === ID_INFO) {
          this.info = parseInfo(buf, p + hdrLen, elEnd);
          gotInfo = true;
        } else if (idR.id === ID_TRACKS) {
          this.tracks = parseTracks(buf, p + hdrLen, elEnd);
          gotTracks = true;
        } else if (idR.id === ID_CUES) {
          this.cues = parseCues(buf, p + hdrLen, elEnd, this.info.timecodeScale, this.segmentDataOffset);
        }
        p = elEnd;
      }
      return { needMore: 0, p };
    };

    let res = scanHead(head, pos);
    // If Tracks/Attachments pushed first Cluster beyond 512 KiB (e.g. anime MKVs with embedded fonts!),
    // fetch up to 4 MiB or use SeekHead offsets directly!
    if ((!gotTracks || !gotInfo) && res.needMore > head.length && res.needMore <= 6 * 1024 * 1024) {
      const more = await this.fetcher.fetchRange(head.length, res.needMore + 65535, signal);
      head = concatBytes([head, more]);
      scanHead(head, res.p);
    }

    // If Tracks or Info live further out via SeekHead (rare muxers), fetch them directly
    if (!gotInfo && seekMap[ID_INFO] !== undefined) {
      const off = this.segmentDataOffset + seekMap[ID_INFO];
      const b = await this.fetcher.fetchRange(off, off + 65535, signal);
      const i = readVintId(b, 0, b.length);
      const s = i ? readVintSize(b, i.len, b.length) : null;
      if (i && s && s.size > 0) {
        this.info = parseInfo(b, i.len + s.len, Math.min(b.length, i.len + s.len + s.size));
        gotInfo = true;
      }
    }
    if (!gotTracks && seekMap[ID_TRACKS] !== undefined) {
      const off = this.segmentDataOffset + seekMap[ID_TRACKS];
      const b = await this.fetcher.fetchRange(off, off + 262143, signal);
      const i = readVintId(b, 0, b.length);
      const s = i ? readVintSize(b, i.len, b.length) : null;
      if (i && s && s.size > 0) {
        this.tracks = parseTracks(b, i.len + s.len, Math.min(b.length, i.len + s.len + s.size));
        gotTracks = true;
      }
    }

    // Parse Cues via SeekHead (instant 1-request seek table for entire movie/episode!)
    if (!this.cues.length && seekMap[ID_CUES] !== undefined) {
      cuesOffset = this.segmentDataOffset + seekMap[ID_CUES];
      const endByte = this.fetcher.fileSize > 0
        ? Math.min(this.fetcher.fileSize - 1, cuesOffset + 524287)
        : cuesOffset + 524287;
      try {
        const cb = await this.fetcher.fetchRange(cuesOffset, endByte, signal);
        const ci = readVintId(cb, 0, cb.length);
        const cs = ci ? readVintSize(cb, ci.len, cb.length) : null;
        if (ci && ci.id === ID_CUES && cs && cs.size > 0) {
          let cueBuf = cb;
          const fullLen = ci.len + cs.len + cs.size;
          if (fullLen > cueBuf.length && fullLen <= 4 * 1024 * 1024) {
            const rest = await this.fetcher.fetchRange(cuesOffset + cueBuf.length, cuesOffset + fullLen - 1, signal);
            cueBuf = concatBytes([cueBuf, rest]);
          }
          this.cues = parseCues(cueBuf, ci.len + cs.len, Math.min(cueBuf.length, fullLen), this.info.timecodeScale, this.segmentDataOffset);
        }
      } catch (_) {}
    }

    // Locate first cluster cleanly
    if (firstCluster >= 0) {
      this.firstClusterOffset = firstCluster;
    } else if (this.cues.length > 0) {
      this.firstClusterOffset = this.cues[0].fileOffset;
    } else if (seekMap[ID_CLUSTER] !== undefined) {
      this.firstClusterOffset = this.segmentDataOffset + seekMap[ID_CLUSTER];
    } else {
      // Scan forward up to 8 MiB in chunks to skip embedded font Attachments
      let scanOff = head.length;
      let found = -1;
      for (let step = 0; step < 12 && found < 0; step++) {
        const ch = await this.fetcher.fetchRange(scanOff, scanOff + 524287, signal);
        if (!ch.length) break;
        for (let k = 0; k <= ch.length - 4; k++) {
          if (ch[k] === 0x1F && ch[k + 1] === 0x43 && ch[k + 2] === 0xB6 && ch[k + 3] === 0x75) {
            found = scanOff + k;
            break;
          }
        }
        scanOff += ch.length;
      }
      this.firstClusterOffset = found >= 0 ? found : this.segmentDataOffset;
    }

    this.tracksByNum.clear();
    for (const tr of this.tracks) this.tracksByNum.set(tr.number, tr);

    // Pick video track
    const videos = this.tracks.filter((t) => t.type === 1);
    const audios = this.tracks.filter((t) => t.type === 2);
    const subs = this.tracks.filter((t) => t.type === 17);

    this.videoTrack = videos.find((t) => t.isDefault) || videos[0] || null;
    if (!this.videoTrack) throw new Error('No video track found in MKV');

    // Pick preferred audio track (by index in audio list or track number)
    this.selectAudioTrack(audios, cfg.preferredAudioIndex, cfg.preferredAudioLang);

    // Determine video codec string & init segment
    let videoMime = '';
    let hevcTag = 'hvc1';
    if (this.videoTrack.codecId === 'V_MPEG4/ISO/AVC') {
      videoMime = 'video/mp4; codecs="' + buildAvcCodecString(this.videoTrack.codecPrivate) + '"';
    } else if (this.videoTrack.codecId === 'V_MPEGH/ISO/HEVC') {
      const hvc1 = 'video/mp4; codecs="' + buildHevcCodecString(this.videoTrack.codecPrivate, 'hvc1') + '"';
      const hev1 = 'video/mp4; codecs="' + buildHevcCodecString(this.videoTrack.codecPrivate, 'hev1') + '"';
      if (this.mseVideoSupport.hvc1 === false && this.mseVideoSupport.hev1 !== false) {
        hevcTag = 'hev1';
        videoMime = hev1;
      } else {
        videoMime = hvc1;
      }
    } else if (this.videoTrack.codecId === 'V_AV1') {
      videoMime = 'video/mp4; codecs="' + buildAv1CodecString(this.videoTrack.codecPrivate) + '"';
    } else if (this.videoTrack.codecId === 'V_VP9') {
      videoMime = 'video/mp4; codecs="vp09.00.10.08"';
    } else {
      throw new Error('Video codec not supported by browser MSE: ' + this.videoTrack.codecId);
    }

    this.videoInitBytes = buildVideoInitSegment(this.videoTrack, 1, this.videoTimescale, hevcTag);
    this.videoInitSent = false;

    const audioPlan = this.planAudioMode(this.audioTrack);

    // Send parsed metadata + subtitle headers to main thread
    const subtitleTracksMeta = subs.map((s, idx) => ({
      mkvTrackNum: s.number,
      subIndex: idx,
      codecId: s.codecId,
      language: s.language || 'und',
      name: s.name || '',
      isDefault: s.isDefault,
      isForced: s.isForced,
      assHeader: (s.codecId === 'S_TEXT/ASS' || s.codecId === 'S_TEXT/SSA') && s.codecPrivate
        ? textDecoder.decode(s.codecPrivate)
        : '',
    }));

    const audioTracksMeta = audios.map((a, idx) => ({
      mkvTrackNum: a.number,
      audioIndex: idx,
      codecId: a.codecId,
      language: a.language || 'und',
      name: a.name || '',
      channels: a.channels || 2,
      sampleRate: Math.round(a.sampleRate || 48000),
      isDefault: a.isDefault,
    }));

    postMessage({
      type: 'ready',
      route: this.fetcher.route,
      durationSec: this.info.durationSec,
      cuesCount: this.cues.length,
      videoMime,
      videoTrack: {
        number: this.videoTrack.number,
        codecId: this.videoTrack.codecId,
        width: this.videoTrack.width,
        height: this.videoTrack.height,
      },
      audioMode: audioPlan.mode,
      audioMime: audioPlan.mime,
      keepaliveAudioMime: audioPlan.mode === 'wasm' && this.mseAudioSupport.aac !== false ? 'audio/mp4; codecs="mp4a.40.2"' : '',
      audioWasmCodec: audioPlan.wasmCodec,
      activeAudioTrackNum: this.audioTrack ? this.audioTrack.number : -1,
      audioTracks: audioTracksMeta,
      subtitleTracks: subtitleTracksMeta,
    });
  }

  selectAudioTrack(audios, prefIdx, prefLang) {
    if (!audios.length) {
      this.audioTrack = null;
      return;
    }
    if (typeof prefIdx === 'number' && prefIdx >= 0 && prefIdx < audios.length) {
      this.audioTrack = audios[prefIdx];
      return;
    }
    if (prefLang) {
      const want = prefLang.toLowerCase();
      const match = audios.find((a) => (a.language || '').toLowerCase().startsWith(want.slice(0, 2)));
      if (match) {
        this.audioTrack = match;
        return;
      }
    }
    this.audioTrack = audios.find((a) => a.isDefault) || audios[0];
  }

  planAudioMode(tr) {
    if (!tr) {
      this.audioMode = 'none';
      return { mode: 'none', mime: '', wasmCodec: '' };
    }
    const cid = tr.codecId || '';
    const sr = Math.round(tr.sampleRate || 48000);
    this.audioTimescale = cid === 'A_OPUS' ? 48000 : sr;

    if (cid.startsWith('A_AAC')) {
      this.audioMode = 'mse';
      return { mode: 'mse', mime: 'audio/mp4; codecs="mp4a.40.2"', wasmCodec: '' };
    }
    if (cid === 'A_OPUS') {
      if (this.mseAudioSupport.opus !== false) {
        this.audioMode = 'mse';
        return { mode: 'mse', mime: 'audio/mp4; codecs="opus"', wasmCodec: '' };
      }
      this.audioMode = 'wasm';
      return { mode: 'wasm', mime: '', wasmCodec: 'opus' };
    }
    if (cid === 'A_AC3') {
      if (this.mseAudioSupport.ac3) {
        this.audioMode = 'mse';
        return { mode: 'mse', mime: 'audio/mp4; codecs="ac-3"', wasmCodec: '' };
      }
      this.audioMode = 'wasm';
      return { mode: 'wasm', mime: '', wasmCodec: 'ac3' };
    }
    if (cid === 'A_EAC3') {
      if (this.mseAudioSupport.eac3) {
        this.audioMode = 'mse';
        return { mode: 'mse', mime: 'audio/mp4; codecs="ec-3"', wasmCodec: '' };
      }
      this.audioMode = 'wasm';
      return { mode: 'wasm', mime: '', wasmCodec: 'eac3' };
    }
    if (cid === 'A_DTS') {
      this.audioMode = 'wasm';
      return { mode: 'wasm', mime: '', wasmCodec: 'dca' };
    }
    if (cid === 'A_FLAC') {
      if (this.mseAudioSupport.flac) {
        this.audioMode = 'mse';
        return { mode: 'mse', mime: 'audio/mp4; codecs="flac"', wasmCodec: '' };
      }
      this.audioMode = 'wasm';
      return { mode: 'wasm', mime: '', wasmCodec: 'flac' };
    }
    // Fallback: try libav WASM decoder for any exotic audio codec!
    this.audioMode = 'wasm';
    return { mode: 'wasm', mime: '', wasmCodec: cid.toLowerCase().replace(/^a_/, '') };
  }

  resolveSeekOffset(targetSec) {
    if (!targetSec || targetSec <= 0.5) return this.firstClusterOffset;
    if (this.cues.length > 0) {
      let lo = 0, hi = this.cues.length - 1, best = 0;
      while (lo <= hi) {
        const mid = (lo + hi) >> 1;
        if (this.cues[mid].timeSec <= targetSec) {
          best = mid;
          lo = mid + 1;
        } else {
          hi = mid - 1;
        }
      }
      return this.cues[best].fileOffset;
    }
    // Approximate linear byte seek if Cues absent, then resync to Cluster magic 1F 43 B6 75
    if (this.info.durationSec > 0 && this.fetcher.fileSize > this.firstClusterOffset) {
      const frac = Math.max(0, Math.min(0.98, targetSec / this.info.durationSec));
      return Math.floor(this.firstClusterOffset + frac * (this.fetcher.fileSize - this.firstClusterOffset));
    }
    return this.firstClusterOffset;
  }

  async seek(targetSec) {
    if (!this.fetcher || !this.videoTrack) return;
    this.sessionGen++;
    const gen = this.sessionGen;
    if (this.abortCtrl) {
      try { this.abortCtrl.abort(); } catch (_) {}
    }
    this.abortCtrl = new AbortController();
    this.running = true;
    this.paused = false;
    this.resetMuxState();
    this.readPos = this.resolveSeekOffset(targetSec);
    this.streamBuf = new Uint8Array(0);
    postMessage({ type: 'seeked', targetSec });
    try {
      await this.streamLoop(gen);
    } catch (err) {
      if (gen !== this.sessionGen) return;
      if (err && err.name === 'AbortError') return;
      postMessage({ type: 'error', message: (err && err.message) || String(err) });
    }
  }

  async switchAudio(mkvTrackNum, currentTimeSec) {
    const tr = this.tracksByNum.get(mkvTrackNum);
    if (!tr || tr.type !== 2) return;
    this.audioTrack = tr;
    this.audioInitSent = false;
    this.keepaliveInitSent = false;
    const plan = this.planAudioMode(tr);
    postMessage({
      type: 'audioSwitched',
      audioMode: plan.mode,
      audioMime: plan.mime,
      keepaliveAudioMime: plan.mode === 'wasm' && this.mseAudioSupport.aac !== false ? 'audio/mp4; codecs="mp4a.40.2"' : '',
      audioWasmCodec: plan.wasmCodec,
      activeAudioTrackNum: tr.number,
      sampleRate: Math.round(tr.sampleRate || 48000),
      channels: tr.channels || 2,
    });
    await this.seek(currentTimeSec || 0);
  }

  async streamLoop(gen) {
    const CHUNK = 1024 * 1024; // 1 MiB Range chunks
    const signal = this.abortCtrl.signal;

    // If seeking without Cues landed mid-cluster, resync to next 1F 43 B6 75 cluster header
    let needResync = this.readPos > this.firstClusterOffset && this.cues.length === 0;

    while (this.running && gen === this.sessionGen) {
      await this.waitIfPaused(gen);
      if (!this.running || gen !== this.sessionGen) return;

      if (this.fetcher.fileSize > 0 && this.readPos >= this.fetcher.fileSize) {
        this.flushAllFragments();
        postMessage({ type: 'eos' });
        return;
      }

      const endPos = this.readPos + CHUNK - 1;
      const chunk = await this.fetcher.fetchRange(this.readPos, endPos, signal);
      if (gen !== this.sessionGen) return;
      if (!chunk || chunk.length === 0) {
        this.flushAllFragments();
        postMessage({ type: 'eos' });
        return;
      }
      this.readPos += chunk.length;

      this.streamBuf = this.streamBuf.length ? concatBytes([this.streamBuf, chunk]) : chunk;

      if (needResync) {
        let found = -1;
        for (let i = 0; i <= this.streamBuf.length - 4; i++) {
          if (this.streamBuf[i] === 0x1F && this.streamBuf[i + 1] === 0x43 &&
              this.streamBuf[i + 2] === 0xB6 && this.streamBuf[i + 3] === 0x75) {
            found = i;
            break;
          }
        }
        if (found < 0) {
          this.streamBuf = this.streamBuf.slice(Math.max(0, this.streamBuf.length - 3));
          continue;
        }
        this.streamBuf = this.streamBuf.subarray(found);
        needResync = false;
      }

      this.consumeStreamBuffer();
    }
  }

  consumeStreamBuffer() {
    let pos = 0;
    const buf = this.streamBuf;
    const len = buf.length;

    while (pos + 12 <= len) {
      const idR = readVintId(buf, pos, len);
      if (!idR) break;
      const szR = readVintSize(buf, pos + idR.len, len);
      if (!szR) break;
      const hdrLen = idR.len + szR.len;

      if (idR.id === ID_CLUSTER) {
        // Handle both known-size and unknown-size Clusters
        if (!szR.unknown) {
          const clusterEnd = pos + hdrLen + szR.size;
          if (clusterEnd > len) {
            // Wait for entire cluster if reasonably sized (< 16 MiB), else stream sub-elements
            if (szR.size < 16 * 1024 * 1024) break;
          } else {
            this.processCluster(buf, pos + hdrLen, clusterEnd);
            pos = clusterEnd;
            continue;
          }
        }
        // Unknown-size or giant cluster: advance into cluster children until next top-level element
        const nextTop = this.findNextTopLevel(buf, pos + hdrLen);
        if (nextTop < 0) break;
        this.processCluster(buf, pos + hdrLen, nextTop);
        pos = nextTop;
      } else if (idR.id === ID_CUES || idR.id === ID_SEEK_HEAD || idR.id === 0x1043A770 || idR.id === 0x1254C367 || idR.id === 0xEC) {
        // Non-cluster top-level element (Cues, Chapters, Tags, Void) -> skip cleanly
        if (szR.unknown) { pos += hdrLen; continue; }
        const elEnd = pos + hdrLen + szR.size;
        if (elEnd > len) break;
        pos = elEnd;
      } else {
        // Resync byte-by-byte to next Cluster ID 1F 43 B6 75
        let found = -1;
        for (let k = pos + 1; k <= len - 4; k++) {
          if (buf[k] === 0x1F && buf[k + 1] === 0x43 && buf[k + 2] === 0xB6 && buf[k + 3] === 0x75) {
            found = k;
            break;
          }
        }
        if (found < 0) {
          pos = Math.max(pos, len - 3);
          break;
        }
        pos = found;
      }
    }

    if (pos > 0) {
      this.streamBuf = buf.slice(pos);
    }
  }

  findNextTopLevel(buf, start) {
    for (let k = start; k <= buf.length - 4; k++) {
      if (buf[k] === 0x1F && buf[k + 1] === 0x43 && buf[k + 2] === 0xB6 && buf[k + 3] === 0x75) return k;
      if (buf[k] === 0x1C && buf[k + 1] === 0x53 && buf[k + 2] === 0xBB && buf[k + 3] === 0x6B) return k;
    }
    return -1;
  }

  processCluster(buf, start, end) {
    let clusterTime = 0;
    let pos = start;
    const scaleNs = this.info.timecodeScale || 1000000;
    const scaleSec = scaleNs / 1e9;

    const wasmAudioBatch = [];
    const subBatch = [];

    while (pos < end) {
      const idR = readVintId(buf, pos, end); if (!idR) break; pos += idR.len;
      const szR = readVintSize(buf, pos, end); if (!szR || szR.size < 0) break; pos += szR.len;
      const elEnd = Math.min(end, pos + szR.size);

      if (idR.id === ID_CLUSTER_TIME) {
        clusterTime = readUint(buf, pos, szR.size);
        this.lastClusterTimeSec = clusterTime * scaleSec;
      } else if (idR.id === ID_SIMPLE_BLOCK) {
        this.handleBlock(buf, pos, elEnd, clusterTime, scaleSec, 0, null, wasmAudioBatch, subBatch);
      } else if (idR.id === ID_BLOCK_GROUP) {
        let blockStart = -1, blockEnd = -1, blockDur = 0, hasRef = false;
        let p2 = pos;
        while (p2 < elEnd) {
          const i2 = readVintId(buf, p2, elEnd); if (!i2) break; p2 += i2.len;
          const s2 = readVintSize(buf, p2, elEnd); if (!s2 || s2.size < 0) break; p2 += s2.len;
          const se = Math.min(elEnd, p2 + s2.size);
          if (i2.id === ID_BLOCK) { blockStart = p2; blockEnd = se; }
          else if (i2.id === ID_BLOCK_DURATION) blockDur = readUint(buf, p2, s2.size);
          else if (i2.id === ID_REF_BLOCK) hasRef = true;
          p2 = se;
        }
        if (blockStart >= 0) {
          this.handleBlock(buf, blockStart, blockEnd, clusterTime, scaleSec, blockDur * scaleSec, !hasRef, wasmAudioBatch, subBatch);
        }
      }
      pos = elEnd;
    }

    if (wasmAudioBatch.length) {
      const transfers = wasmAudioBatch.map((p) => p.data.buffer);
      postMessage({ type: 'wasmAudio', packets: wasmAudioBatch }, transfers);
    }
    if (subBatch.length) {
      postMessage({ type: 'subtitles', cues: subBatch });
    }

    // Flush fMP4 fragments cleanly every ~1.5s or >= 36 video frames
    if (this.videoQueue.length >= 36 || (this.videoQueue.length >= 8 && this.videoQueue[this.videoQueue.length - 1].ptsSec - this.videoQueue[0].ptsSec >= 1.5)) {
      this.flushVideoFragment(false);
    }
    if (this.audioMode === 'mse' && this.audioQueue.length >= 24) {
      this.flushAudioFragment(false);
    }
  }

  handleBlock(buf, start, end, clusterTime, scaleSec, durSec, keyOverride, wasmAudioBatch, subBatch) {
    const trPeek = readVintSize(buf, start, end);
    if (!trPeek) return;
    const track = this.tracksByNum.get(trPeek.size);
    if (!track) return;

    const wantVideo = this.videoTrack && track.number === this.videoTrack.number;
    const wantAudio = this.audioTrack && track.number === this.audioTrack.number && this.audioMode !== 'none';
    const wantSub = track.type === 17 && (track.codecId === 'S_TEXT/UTF8' || track.codecId === 'S_TEXT/ASS' || track.codecId === 'S_TEXT/SSA');
    if (!wantVideo && !wantAudio && !wantSub) return;

    const blk = extractFramesFromBlock(buf, start, end, track);
    if (!blk || !blk.frames.length) return;

    const basePtsSec = Math.max(0, (clusterTime + blk.relTime) * scaleSec);
    const isKey = keyOverride !== null ? keyOverride : blk.isKey;

    if (wantVideo) {
      if (this.waitingVideoKey) {
        if (!isKey) return;
        this.waitingVideoKey = false;
      }
      const frameDurSec = track.defaultDuration > 0 ? track.defaultDuration / 1e9 : (1 / 23.976);
      for (let i = 0; i < blk.frames.length; i++) {
        this.videoQueue.push({
          ptsSec: basePtsSec + i * frameDurSec,
          isKey: i === 0 && isKey,
          data: blk.frames[i].slice(), // detached owned copy
        });
      }
    } else if (wantAudio) {
      let frameDurSec = track.defaultDuration > 0 ? track.defaultDuration / 1e9 : 0;
      if (!frameDurSec) {
        if (track.codecId.startsWith('A_AAC')) frameDurSec = 1024 / (track.sampleRate || 48000);
        else if (track.codecId === 'A_OPUS') frameDurSec = 0.020;
        else if (track.codecId === 'A_AC3' || track.codecId === 'A_EAC3') frameDurSec = 1536 / (track.sampleRate || 48000);
        else frameDurSec = 0.021333;
      }
      for (let i = 0; i < blk.frames.length; i++) {
        const pts = basePtsSec + i * frameDurSec;
        const copy = blk.frames[i].slice();
        if (this.audioMode === 'mse') {
          this.audioQueue.push({ ptsSec: pts, durSec: frameDurSec, data: copy });
        } else if (this.audioMode === 'wasm') {
          wasmAudioBatch.push({ ptsSec: pts, durSec: frameDurSec, data: copy });
        }
      }
    } else if (wantSub) {
      const text = textDecoder.decode(blk.frames[0]);
      const endSec = durSec > 0 ? basePtsSec + durSec : basePtsSec + 4.0;
      if (track.codecId === 'S_TEXT/UTF8') {
        subBatch.push({
          trackNum: track.number,
          kind: 'srt',
          startSec: basePtsSec,
          endSec,
          text,
        });
      } else {
        // Matroska S_TEXT/ASS block: ReadOrder,Layer,Style,Name,MarginL,MarginR,MarginV,Effect,Text
        const parts = [];
        let cur = 0;
        for (let c = 0; c < 8; c++) {
          const comma = text.indexOf(',', cur);
          if (comma < 0) break;
          parts.push(text.slice(cur, comma));
          cur = comma + 1;
        }
        const dialogueText = text.slice(cur);
        subBatch.push({
          trackNum: track.number,
          kind: 'ass',
          startSec: basePtsSec,
          endSec,
          readOrder: parseInt(parts[0] || '0', 10) || 0,
          layer: parseInt(parts[1] || '0', 10) || 0,
          style: parts[2] || 'Default',
          name: parts[3] || '',
          marginL: parseInt(parts[4] || '0', 10) || 0,
          marginR: parseInt(parts[5] || '0', 10) || 0,
          marginV: parseInt(parts[6] || '0', 10) || 0,
          effect: parts[7] || '',
          text: dialogueText,
        });
      }
    }
  }

  flushVideoFragment(isFinal) {
    // Keep 4 trailing frames (unless final) so B-frame CTS / duration lookahead is smooth across fragment boundaries!
    const keep = isFinal ? 0 : Math.min(4, Math.max(0, this.videoQueue.length - 8));
    const count = this.videoQueue.length - keep;
    if (count <= 0) return;

    if (!this.videoInitSent) {
      this.videoInitSent = true;
      const initCopy = this.videoInitBytes.slice();
      postMessage({ type: 'init', media: 'video', data: initCopy }, [initCopy.buffer]);
    }

    const batch = this.videoQueue.splice(0, count);
    const ts = this.videoTimescale;
    const defDurTicks = this.videoTrack.defaultDuration > 0
      ? Math.round((this.videoTrack.defaultDuration / 1e9) * ts)
      : Math.round(ts / 23.976);

    // Maintain exact ISO BMFF invariant: DTS[i] == baseDecodeTime + sum(dur[0..i-1]),
    // and PTS[i] == DTS[i] + CTS[i] == exact ptsTicks (zero drift over hours!)
    const sortedPts = batch.map((s) => Math.round(s.ptsSec * ts)).sort((a, b) => a - b);

    // Estimate per-frame duration from median positive sorted PTS delta when DefaultDuration is absent
    let estDur = defDurTicks;
    if (sortedPts.length >= 2) {
      const diffs = [];
      for (let i = 1; i < sortedPts.length; i++) {
        const d = sortedPts[i] - sortedPts[i - 1];
        if (d > 200 && d < ts) diffs.push(d);
      }
      if (diffs.length) {
        diffs.sort((a, b) => a - b);
        estDur = diffs[diffs.length >> 1];
      }
    }

    // Anchor runningDts at earliest sorted PTS on first fragment after start/seek,
    // or seamlessly at the exact end of the previous fragment (this.lastVideoDts).
    let runningDts = this.lastVideoDts === null ? sortedPts[0] : this.lastVideoDts;
    // If there was a large discontinuity (e.g. multi-second gap), snap runningDts forward
    if (sortedPts[0] - runningDts > ts * 2) {
      runningDts = sortedPts[0];
    }

    const baseDecodeTime = runningDts;
    const samples = new Array(batch.length);
    for (let i = 0; i < batch.length; i++) {
      const ptsTicks = Math.round(batch[i].ptsSec * ts);
      let dur = estDur;
      if (i + 1 < sortedPts.length) {
        const nextDelta = sortedPts[i + 1] - sortedPts[i];
        if (nextDelta > 0 && nextDelta < ts * 2) dur = nextDelta;
      }
      dur = Math.max(1, dur);
      const cts = ptsTicks - runningDts;
      samples[i] = {
        dts: runningDts,
        duration: dur,
        cts,
        isKey: batch[i].isKey,
        data: batch[i].data,
      };
      runningDts += dur;
    }
    this.lastVideoDts = runningDts;

    const seg = buildMediaSegment(this.videoSeq++, 1, baseDecodeTime, samples, true);
    if (seg) {
      postMessage({ type: 'segment', media: 'video', data: seg, ptsSec: batch[0].ptsSec }, [seg.buffer]);
    }
    if (this.audioMode === 'wasm' && this.mseAudioSupport.aac !== false) {
      this.emitKeepaliveAudioForWindow(baseDecodeTime / ts, runningDts / ts);
    }
  }

  emitKeepaliveAudioForWindow(startSec, endSec) {
    if (endSec <= startSec) return;
    if (!this.keepaliveInitSent) {
      this.keepaliveInitSent = true;
      const initBytes = buildAudioInitSegment(KEEPALIVE_AAC_TRACK, 2, 48000, KEEPALIVE_AAC_FRAME);
      postMessage({ type: 'init', media: 'audio', data: initBytes }, [initBytes.buffer]);
    }
    const sr = 48000;
    const frameDur = 1024;
    let dts = this.lastKeepaliveDts !== null ? this.lastKeepaliveDts : Math.round(startSec * sr);
    const targetEnd = Math.round(endSec * sr);
    if (dts > targetEnd + sr) dts = Math.round(startSec * sr);
    const samples = [];
    const baseDts = dts;
    while (dts < targetEnd && samples.length < 200) {
      samples.push({ dts, duration: frameDur, cts: 0, isKey: true, data: KEEPALIVE_AAC_FRAME });
      dts += frameDur;
    }
    if (!samples.length) return;
    this.lastKeepaliveDts = dts;
    const seg = buildMediaSegment(this.audioSeq++, 2, baseDts, samples, false);
    if (seg) {
      postMessage({ type: 'segment', media: 'audio', data: seg, ptsSec: baseDts / sr }, [seg.buffer]);
    }
  }

  flushAudioFragment(isFinal) {
    if (this.audioMode !== 'mse' || !this.audioQueue.length) return;
    const count = isFinal ? this.audioQueue.length : this.audioQueue.length - 1;
    if (count <= 0) return;

    const batch = this.audioQueue.splice(0, count);
    if (!this.audioInitSent) {
      this.audioInitSent = true;
      const initBytes = buildAudioInitSegment(this.audioTrack, 2, this.audioTimescale, batch[0].data);
      postMessage({ type: 'init', media: 'audio', data: initBytes }, [initBytes.buffer]);
    }

    const ts = this.audioTimescale;
    const samples = new Array(batch.length);
    for (let i = 0; i < batch.length; i++) {
      const s = batch[i];
      let dts = Math.round(s.ptsSec * ts);
      if (this.lastAudioDts !== null && Math.abs(dts - this.lastAudioDts) < ts * 0.15) {
        dts = this.lastAudioDts;
      }
      let dur = Math.max(1, Math.round(s.durSec * ts));
      if (i + 1 < batch.length) {
        const nextDts = Math.round(batch[i + 1].ptsSec * ts);
        const diff = nextDts - dts;
        if (diff > 0 && diff < ts * 0.5) dur = diff;
      }
      samples[i] = { dts, duration: dur, cts: 0, isKey: true, data: s.data };
      this.lastAudioDts = dts + dur;
    }

    const seg = buildMediaSegment(this.audioSeq++, 2, samples[0].dts, samples, false);
    if (seg) {
      postMessage({ type: 'segment', media: 'audio', data: seg, ptsSec: batch[0].ptsSec }, [seg.buffer]);
    }
  }

  flushAllFragments() {
    this.flushVideoFragment(true);
    this.flushAudioFragment(true);
  }
}

const session = new MkvRemuxSession();

self.onmessage = (ev) => {
  const msg = ev.data || {};
  switch (msg.cmd) {
    case 'start':
      session.start(msg);
      break;
    case 'seek':
      session.seek(msg.timeSec || 0);
      break;
    case 'pause':
      session.setPaused(true);
      break;
    case 'resume':
      session.setPaused(false);
      break;
    case 'switchAudio':
      session.switchAudio(msg.trackNum, msg.currentTimeSec || 0);
      break;
    case 'stop':
      session.stop();
      break;
  }
};
