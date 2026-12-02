use std::borrow::Cow;
use std::io::Cursor;

use symphonia::core::checksum::Crc32;
use symphonia::core::codecs::audio::well_known::{CODEC_ID_AAC, CODEC_ID_OPUS};
use symphonia::core::formats::FormatReader;
use symphonia::core::io::{MediaSourceStream, Monitor};
use symphonia::default::formats::{IsoMp4Reader, MkvReader, OggReader};

pub const MAX_AUDIO_BYTES: usize = 4 * 1024 * 1024;
const MAX_AUDIO_SECONDS: u64 = 60;
const MAX_PACKETS: usize = 24_100;
const MAX_AAC_PACKETS: usize = 6_100;
const OPUS_RATE: u32 = 48_000;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AudioFormat {
    Webm,
    Mp4,
    Ogg,
}

impl AudioFormat {
    pub fn mime(self) -> &'static str {
        match self {
            Self::Webm => "audio/webm",
            Self::Mp4 => "audio/mp4",
            Self::Ogg => "audio/ogg",
        }
    }

    pub fn filename(self) -> &'static str {
        match self {
            Self::Webm => "audio.webm",
            Self::Mp4 => "audio.mp4",
            Self::Ogg => "audio.ogg",
        }
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AudioError {
    Empty,
    TooLarge,
    Invalid,
    Unsupported,
    TooLong,
    DurationUnverified,
}

pub fn validate(bytes: &[u8]) -> Result<AudioFormat, AudioError> {
    if bytes.is_empty() {
        return Err(AudioError::Empty);
    }
    if bytes.len() > MAX_AUDIO_BYTES {
        return Err(AudioError::TooLarge);
    }

    let stream = MediaSourceStream::new(Box::new(Cursor::new(bytes)), Default::default());
    let opts = Default::default();
    let (format, mut reader): (AudioFormat, Box<dyn FormatReader + '_>) =
        if bytes.starts_with(b"OggS") {
            validate_ogg_pages(bytes)?;
            (
                AudioFormat::Ogg,
                Box::new(OggReader::try_new(stream, opts).map_err(|_| AudioError::Invalid)?),
            )
        } else if bytes.get(4..8) == Some(b"ftyp") {
            validate_mp4_boxes(bytes)?;
            (
                AudioFormat::Mp4,
                Box::new(IsoMp4Reader::try_new(stream, opts).map_err(|_| AudioError::Invalid)?),
            )
        } else if bytes.starts_with(b"\x1a\x45\xdf\xa3") {
            let stream = MediaSourceStream::new(
                Box::new(Cursor::new(checked_webm(bytes)?)),
                Default::default(),
            );
            (
                AudioFormat::Webm,
                Box::new(MkvReader::try_new(stream, opts).map_err(|_| AudioError::Invalid)?),
            )
        } else {
            return Err(AudioError::Unsupported);
        };

    let [track] = reader.tracks() else {
        return Err(AudioError::Unsupported);
    };
    let params = track
        .codec_params
        .as_ref()
        .and_then(|p| p.audio())
        .ok_or(AudioError::Unsupported)?;
    let expected_codec = if format == AudioFormat::Mp4 {
        CODEC_ID_AAC
    } else {
        CODEC_ID_OPUS
    };
    if params.codec != expected_codec {
        return Err(AudioError::Unsupported);
    }
    let id = track.id;
    let time_base = track.time_base.ok_or(AudioError::DurationUnverified)?;
    let mut aac = if format == AudioFormat::Mp4 {
        Some(
            symphonia::default::get_codecs()
                .make_audio_decoder(params, &Default::default())
                .map_err(|_| AudioError::Unsupported)?,
        )
    } else {
        None
    };

    let (mut count, mut total_samples, mut sample_rate) = (0, 0_u64, None);
    let packet_limit = if aac.is_some() {
        MAX_AAC_PACKETS
    } else {
        MAX_PACKETS
    };
    let mut start = i128::MAX;
    let mut end = i128::MIN;
    while let Some(packet) = reader.next_packet().map_err(|_| AudioError::Invalid)? {
        count += 1;
        if count > packet_limit {
            return Err(AudioError::DurationUnverified);
        }
        if packet.track_id != id {
            return Err(AudioError::Unsupported);
        }
        let (samples, rate) = if let Some(decoder) = &mut aac {
            let decoded = decoder.decode(&packet).map_err(|_| AudioError::Invalid)?;
            (decoded.frames() as u64, decoded.spec().rate())
        } else {
            (
                opus_samples(&packet.data).ok_or(AudioError::Invalid)?,
                OPUS_RATE,
            )
        };
        if rate == 0 || samples == 0 || sample_rate.is_some_and(|old| old != rate) {
            return Err(AudioError::DurationUnverified);
        }
        sample_rate = Some(rate);
        total_samples = total_samples
            .checked_add(samples)
            .ok_or(AudioError::DurationUnverified)?;
        let pts = i128::from(packet.pts.get());
        start = start.min(pts);
        end = end.max(pts + i128::from(packet.dur.get()));
        let span = (end - start) * i128::from(time_base.numer.get());
        if total_samples > MAX_AUDIO_SECONDS * u64::from(rate)
            || span > i128::from(time_base.denom.get()) * i128::from(MAX_AUDIO_SECONDS)
        {
            return Err(AudioError::TooLong);
        }
        while reader.metadata().pop().is_some() {}
    }
    if total_samples == 0 {
        return Err(AudioError::Empty);
    }
    Ok(format)
}

fn opus_samples(packet: &[u8]) -> Option<u64> {
    let (&toc, payload) = packet.split_first()?;
    let config = toc >> 3;
    let per_frame = match config {
        0..=11 => [480, 960, 1920, 2880][usize::from(config % 4)],
        12..=15 => [480, 960][usize::from(config % 2)],
        _ => [120, 240, 480, 960][usize::from(config % 4)],
    };
    let frames = match toc & 3 {
        0 if payload.len() <= 1275 => 1,
        1 if payload.len() % 2 == 0 && payload.len() / 2 <= 1275 => 2,
        2 => {
            let (first, remaining) = opus_frame_length(payload)?;
            let last = remaining.len().checked_sub(first)?;
            (last <= 1275).then_some(2)?
        }
        3 => {
            let (&control, mut remaining) = payload.split_first()?;
            let count = u64::from(control & 63);
            if count == 0 || count * per_frame > 5760 {
                return None;
            }
            let mut padding = 0_usize;
            if control & 64 != 0 {
                loop {
                    let (&n, rest) = remaining.split_first()?;
                    remaining = rest;
                    padding = padding.checked_add(if n == 255 { 254 } else { usize::from(n) })?;
                    if n != 255 {
                        break;
                    }
                }
            }
            remaining = remaining.get(..remaining.len().checked_sub(padding)?)?;
            if control & 128 != 0 {
                let mut sizes = 0_usize;
                for _ in 1..count {
                    let (size, rest) = opus_frame_length(remaining)?;
                    sizes = sizes.checked_add(size)?;
                    remaining = rest;
                }
                if remaining.len().checked_sub(sizes)? > 1275 {
                    return None;
                }
            } else if remaining.len() % count as usize != 0
                || remaining.len() / count as usize > 1275
            {
                return None;
            }
            count
        }
        _ => return None,
    };
    Some(frames * per_frame)
}

fn opus_frame_length(bytes: &[u8]) -> Option<(usize, &[u8])> {
    let (&first, tail) = bytes.split_first()?;
    if first < 252 {
        return Some((usize::from(first), tail));
    }
    let (&second, tail) = tail.split_first()?;
    Some((usize::from(first) + 4 * usize::from(second), tail))
}

fn validate_ogg_pages(mut rest: &[u8]) -> Result<(), AudioError> {
    let mut serial = None;
    let mut sequence = 0_u32;
    let mut continued = false;
    while !rest.is_empty() {
        let header = rest.get(..27).ok_or(AudioError::Invalid)?;
        let flags = header[5];
        if &header[..5] != b"OggS\0" || flags & !7 != 0 || (flags & 1 != 0) != continued {
            return Err(AudioError::Invalid);
        }
        let page_serial = &header[14..18];
        if serial.is_some_and(|s| s != page_serial) || sequence != 0 && flags & 2 != 0 {
            return Err(AudioError::Unsupported);
        }
        if (sequence == 0 && flags & 2 == 0) || bytes_u32_le(&header[18..22]) != sequence {
            return Err(AudioError::Invalid);
        }
        serial = Some(page_serial);
        sequence += 1;
        let table_len = 27 + usize::from(header[26]);
        let table = rest.get(27..table_len).ok_or(AudioError::Invalid)?;
        continued = table.last() == Some(&255);
        let page_len = table_len + table.iter().map(|&n| usize::from(n)).sum::<usize>();
        let page = rest.get(..page_len).ok_or(AudioError::Invalid)?;
        let mut crc = Crc32::new(0);
        crc.process_buf_bytes(&page[..22]);
        crc.process_buf_bytes(&[0; 4]);
        crc.process_buf_bytes(&page[26..]);
        if crc.crc() != bytes_u32_le(&header[22..26]) {
            return Err(AudioError::Invalid);
        }
        rest = &rest[page_len..];
        if flags & 4 != 0 {
            return if rest.is_empty() && !continued {
                Ok(())
            } else {
                Err(AudioError::Invalid)
            };
        }
    }
    Err(AudioError::Invalid)
}

fn bytes_u32_le(bytes: &[u8]) -> u32 {
    u32::from_le_bytes(bytes.try_into().expect("four bytes from a checked header"))
}

fn validate_mp4_boxes(mut rest: &[u8]) -> Result<(), AudioError> {
    let (mut movie, mut media) = (false, false);
    while !rest.is_empty() {
        let header = rest.get(..8).ok_or(AudioError::Invalid)?;
        let (size, overhead) =
            match u32::from_be_bytes(header[..4].try_into().map_err(|_| AudioError::Invalid)?) {
                0 => (rest.len() as u64, 8),
                1 => (
                    u64::from_be_bytes(
                        rest.get(8..16)
                            .ok_or(AudioError::Invalid)?
                            .try_into()
                            .map_err(|_| AudioError::Invalid)?,
                    ),
                    16,
                ),
                size => (u64::from(size), 8),
            };
        let size = usize::try_from(size).map_err(|_| AudioError::Invalid)?;
        if size < overhead || size > rest.len() {
            return Err(AudioError::Invalid);
        }
        match &header[4..8] {
            b"moov" if movie => return Err(AudioError::Invalid),
            b"moov" => movie = true,
            b"mdat" if size > overhead => media = true,
            _ => (),
        }
        rest = &rest[size..];
    }
    if !movie || !media {
        return Err(AudioError::Invalid);
    }
    Ok(())
}

fn checked_webm(bytes: &[u8]) -> Result<Cow<'_, [u8]>, AudioError> {
    let (size, rest) = ebml_size(&bytes[4..]).ok_or(AudioError::Invalid)?;
    let mut header = rest.get(..size).ok_or(AudioError::Invalid)?;
    let segment = &rest[size..];
    let mut webm = false;
    while !header.is_empty() {
        let (id, _, size, unknown, rest) = ebml_element(header).ok_or(AudioError::Invalid)?;
        if unknown {
            return Err(AudioError::Invalid);
        }
        let value = rest.get(..size).ok_or(AudioError::Invalid)?;
        if id == b"\x42\x82" {
            if webm || value != b"webm" {
                return Err(AudioError::Unsupported);
            }
            webm = true;
        }
        header = &rest[size..];
    }
    if !webm || !segment.starts_with(b"\x18\x53\x80\x67") {
        return Err(AudioError::Invalid);
    }
    let (size, payload, unknown) = ebml_vint(&segment[4..]).ok_or(AudioError::Invalid)?;
    if !unknown && size != payload.len() as u64 {
        return Err(AudioError::Invalid);
    }
    let mut patched = Cow::Borrowed(bytes);
    if unknown {
        patch_ebml_size(
            &mut patched,
            bytes.len() - segment.len() + 4,
            segment.len() - 4 - payload.len(),
            payload.len(),
        )?;
    }

    let mut rest = payload;
    while !rest.is_empty() {
        let (id, width, size, unknown, data) = ebml_element(rest).ok_or(AudioError::Invalid)?;
        let used = if unknown {
            if id != b"\x1f\x43\xb6\x75" {
                return Err(AudioError::DurationUnverified);
            }
            let used = webm_cluster_len(data)?;
            let size_at = bytes.len() - rest.len() + id.len();
            patch_ebml_size(&mut patched, size_at, width, used)?;
            used
        } else {
            size
        };
        rest = data.get(used..).ok_or(AudioError::Invalid)?;
    }
    Ok(patched)
}

fn ebml_element(bytes: &[u8]) -> Option<(&[u8], usize, usize, bool, &[u8])> {
    let id_len = bytes.first()?.leading_zeros() as usize + 1;
    if id_len > 4 {
        return None;
    }
    let id = bytes.get(..id_len)?;
    let (size, data, unknown) = ebml_vint(&bytes[id_len..])?;
    let width = bytes.len() - id_len - data.len();
    Some((id, width, usize::try_from(size).ok()?, unknown, data))
}

fn webm_cluster_len(bytes: &[u8]) -> Result<usize, AudioError> {
    let mut rest = bytes;
    while !rest.is_empty() {
        let (id, _, size, unknown, data) = ebml_element(rest).ok_or(AudioError::Invalid)?;
        if matches!(
            id,
            b"\x1f\x43\xb6\x75"
                | b"\x1c\x53\xbb\x6b"
                | b"\x15\x49\xa9\x66"
                | b"\x16\x54\xae\x6b"
                | b"\x11\x4d\x9b\x74"
                | b"\x12\x54\xc3\x67"
                | b"\x19\x41\xa4\x69"
                | b"\x10\x43\xa7\x70"
        ) {
            break;
        }
        if unknown {
            return Err(AudioError::DurationUnverified);
        }
        rest = data.get(size..).ok_or(AudioError::Invalid)?;
    }
    Ok(bytes.len() - rest.len())
}

fn patch_ebml_size(
    bytes: &mut Cow<'_, [u8]>,
    offset: usize,
    width: usize,
    size: usize,
) -> Result<(), AudioError> {
    let marker = 1_u64 << (7 * width);
    if size as u64 >= marker - 1 {
        return Err(AudioError::DurationUnverified);
    }
    let encoded = (marker | size as u64).to_be_bytes();
    bytes.to_mut()[offset..offset + width].copy_from_slice(&encoded[8 - width..]);
    Ok(())
}

fn ebml_size(bytes: &[u8]) -> Option<(usize, &[u8])> {
    let (value, rest, unknown) = ebml_vint(bytes)?;
    (!unknown).then_some((usize::try_from(value).ok()?, rest))
}

fn ebml_vint(bytes: &[u8]) -> Option<(u64, &[u8], bool)> {
    let first = *bytes.first()?;
    let width = first.leading_zeros() as usize + 1;
    if width > 8 {
        return None;
    }
    let mut value = u64::from(first) & (0xff_u64 >> width);
    for &n in bytes.get(1..width)? {
        value = (value << 8) | u64::from(n);
    }
    Some((value, &bytes[width..], value == (1_u64 << (7 * width)) - 1))
}

#[cfg(test)]
mod tests {
    use super::*;

    const WEBM: &[u8] = include_bytes!("../tests/fixtures/voice/short.webm");
    const MP4: &[u8] = include_bytes!("../tests/fixtures/voice/fragmented.mp4");
    const OGG: &[u8] = include_bytes!("../tests/fixtures/voice/short.ogg");

    #[test]
    fn voice_audio_accepts_browser_containers_without_a_duration_header() {
        assert_eq!(validate(WEBM), Ok(AudioFormat::Webm));
        assert_eq!(validate(MP4), Ok(AudioFormat::Mp4));
        assert_eq!(validate(OGG), Ok(AudioFormat::Ogg));
    }

    #[test]
    fn voice_audio_handles_streamed_webm_clusters_and_rejects_a_truncated_block() {
        let mut audio = WEBM.to_vec();
        let cluster = audio
            .windows(4)
            .position(|id| id == b"\x1f\x43\xb6\x75")
            .unwrap()
            + 4;
        let width = audio[cluster].leading_zeros() as usize + 1;
        audio[cluster..cluster + width].fill(0xff);
        audio[cluster] = 0xff_u8 >> (width - 1);
        assert_eq!(validate(&audio), Ok(AudioFormat::Webm));
        audio.pop();
        assert_eq!(validate(&audio), Err(AudioError::Invalid));
    }

    #[test]
    fn voice_audio_rejects_size_duration_and_multiple_tracks() {
        for audio in [
            &include_bytes!("../tests/fixtures/voice/too-long.webm")[..],
            &include_bytes!("../tests/fixtures/voice/too-long.mp4")[..],
            &include_bytes!("../tests/fixtures/voice/too-long.ogg")[..],
        ] {
            assert_eq!(validate(audio), Err(AudioError::TooLong));
        }
        assert_eq!(
            validate(include_bytes!("../tests/fixtures/voice/two-tracks.webm")),
            Err(AudioError::Unsupported)
        );
        assert_eq!(
            validate(&vec![0; MAX_AUDIO_BYTES + 1]),
            Err(AudioError::TooLarge)
        );
        assert_eq!(validate(&[]), Err(AudioError::Empty));
    }

    #[test]
    fn voice_audio_rejects_spoofed_and_corrupt_containers() {
        assert_eq!(validate(b"audio/webm"), Err(AudioError::Unsupported));
        assert_eq!(validate(&MP4[..MP4.len() - 1]), Err(AudioError::Invalid));
        assert_eq!(validate(&OGG[..OGG.len() - 1]), Err(AudioError::Invalid));
        let mut corrupted = OGG.to_vec();
        *corrupted.last_mut().unwrap() ^= 1;
        assert_eq!(validate(&corrupted), Err(AudioError::Invalid));
    }

    #[test]
    fn voice_audio_reads_opus_duration_from_packet_framing() {
        assert_eq!(opus_samples(&[0xf8, 0xff, 0xfe]), Some(960));
        assert_eq!(opus_samples(&[0xf9, 0, 0]), Some(1920));
        assert_eq!(opus_samples(&[0xfb, 6]), Some(5760));
        assert_eq!(opus_samples(&[0xfb, 7]), None);
        assert_eq!(opus_samples(&[0xfb, 0]), None);
        assert_eq!(opus_samples(&[0xf9, 0]), None);
    }
}
