import { t } from './i18n'

/** groupName translates the group names that the engine stores in Turkish. */
export function groupName(v: string): string {
  const texts: Record<string, string> = {
    '': t('Unknown'),
    Diğer: t('Other'),
    Telefon: t('Phone'),
    Tablet: t('Tablet'),
    Bilgisayar: t('Computer'),
    'Akıllı hoparlör': t('Smart speaker'),
  }
  return texts[v] ?? v
}

/** archiveWarning explains a warning code of the 5651 archive. */
export function archiveWarning(code: string): string {
  const texts: Record<string, string> = {
    archive_missing: t('The archive service is not running. The engine keeps the records on its disk meanwhile. Start it with: docker compose --profile law5651 up -d'),
    archive_unreachable: t('The archive service does not answer. The engine keeps the records meanwhile.'),
    no_timestamp_service: t('No timestamp service is set up. Files are closed daily but not stamped.'),
    timestamp_failed: t('The timestamp service refused or did not answer. The file waits and is sent again automatically.'),
    timestamp_untrusted: t('The provider of the timestamps is not known here. Add its root certificate to deploy/tsa-ca.pem, so that the check can confirm them.'),
    engine_unreachable: t('The archive has had no contact with the engine for more than 5 minutes.'),
    video_unreachable: t('The archive has had no contact with the video service for more than 5 minutes. That service keeps its records meanwhile.'),
    edge_unreachable: t('The archive cannot reach one of the other servers. That server keeps its records meanwhile.'),
    write_failed: t('Records cannot be written to the archive disk. The engine keeps them; check the free space.'),
    clock_off: t('The server clock is wrong by more than one second. Check time synchronisation (NTP).'),
    clock_unchecked: t('The server clock could not be compared with a time server.'),
    file_missing: t('A file of the archive is missing or damaged. Run the check below.'),
  }
  return texts[code] ?? code
}

/** videoProblem explains why the last encoder of a video station was refused or cut off. */
export function videoProblem(code: string, limit: number): string {
  const texts: Record<string, string> = {
    wrong_passphrase: t('An encoder used a wrong SRT passphrase.'),
    srt_open: t('An encoder sent by SRT without the passphrase. Use the whole address from this page.'),
    srt_off: t('An encoder tried to send by SRT, which is switched off for this station.'),
    wrong_key: t('An encoder used a wrong stream key.'),
    blocked: t('Too many wrong keys came from the address of an encoder. It can try again in some minutes.'),
    busy: t('The server was too busy to check the key.'),
    quota: t('The traffic of this month is used up.'),
    codec: t('The encoder does not send H.264 and AAC. Choose them in its settings.'),
    keyframes: t('No keyframe came for 20 seconds. Set the keyframe interval to 2 seconds in the encoder.'),
    bitrate: t('The bit rate was above the limit of {0} kbps. Choose a lower one in the encoder.', limit || 50000),
    damaged: t('The data of the encoder were damaged.'),
    timeout: t('The encoder stopped sending. Check its line to the internet.'),
    no_pictures: t('The encoder sent no pictures.'),
    jumps: t('The clock of the encoder jumped again and again. Restart the encoder.'),
    backup: t('The backup video cannot be played. Upload it again.'),
  }
  return texts[code] ?? code
}

/** recordProblem explains why a broadcast is not being recorded. */
export function recordProblem(code: string): string {
  const texts: Record<string, string> = {
    record_full: t('The space for recordings is used up, and all of them are marked “Keep”. Delete some, or ask your administrator for more.'),
    disk_full: t('The disk of the server is almost full. Nothing is recorded until there is space again.'),
    record_slow: t('The disk of the server was too slow. A few seconds are missing, and a new recording was started.'),
    record_failed: t('The recording could not be written to the disk. The server log has the details.'),
  }
  return texts[code] ?? code
}

/** qualityProblem explains why the smaller qualities are missing. */
export const qualityProblem = (code: string): string =>
  code === 'slow'
    ? t('The server is too busy to make the smaller qualities. It tries again in a minute; the main quality is not affected.')
    : t('The smaller qualities cannot be made now. The server tries again; the main quality is not affected.')

/** instantProblem explains why viewers get HLS instead of WebRTC. */
export const instantProblem = (code: string): string =>
  code === 'b_frames'
    ? t('WebRTC does not work, because the encoder uses B-frames. Set them to 0; with x264 in OBS choose the tune “zerolatency”. Until then viewers get HLS.')
    : t('WebRTC has no sound now, because it cannot be converted. The server tries again.')

/** targetProblem explains why another platform does not get the stream. */
export function targetProblem(code: string): string {
  const texts: Record<string, string> = {
    address: t('This address cannot be used.'),
    refused: t('The platform does not take the stream. Check the stream key.'),
    unreachable: t('The platform cannot be reached.'),
    lost: t('The platform ended the connection. The server tries again.'),
    slow: t('The line to the platform is too slow. The server tries again.'),
    service: t('The service for other platforms does not run.'),
  }
  return texts[code] ?? code
}
