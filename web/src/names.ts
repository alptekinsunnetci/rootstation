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
    edge_unreachable: t('The archive cannot reach one of the other servers. That server keeps its records meanwhile.'),
    write_failed: t('Records cannot be written to the archive disk. The engine keeps them; check the free space.'),
    clock_off: t('The server clock is wrong by more than one second. Check time synchronisation (NTP).'),
    clock_unchecked: t('The server clock could not be compared with a time server.'),
    file_missing: t('A file of the archive is missing or damaged. Run the check below.'),
  }
  return texts[code] ?? code
}
