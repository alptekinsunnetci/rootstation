import { t } from './i18n'

// Messages of the server that people can get to see, written as in the Go code.
// internal/panel/messages_test.go reports keys that the server no longer has.
const known: Record<string, (a: string[]) => string> = {
  // Settings of stations and of the server
  'alias %q is already used by %s': (a) => t('The short mount {0} is already in use. Choose another one.', a[0]!),
  'mount %s/%s: invalid alias %q': (a) => t('The short mount {0} is not possible. Use a single part with letters, digits, dots, hyphens and underscores.', a[2]!),
  'station %s: mount %q is defined twice': (a) => t('There is already a mount named {0}.', a[1]!),
  'station %s: invalid mount name %q': (a) => t('The mount name {0} is not possible. Choose another one.', a[1]!),
  'invalid domain %q': (a) => t('{0} is not a domain. Enter it without https://, for example yayin.example.com.', a[0]!),
  'stream_domain and panel_domain must differ': () => t('The streams and the panel need different domains.'),
  'the home page is larger than %d KB': (a) => t('The home page is too large. At most {0} KB are possible.', a[0]!),
  'the web address must start with http:// or https://': () => t('The web address must begin with http:// or https://.'),
  'a name is required and texts must not be too long': () => t('Enter a name. If there is one, a text is too long.'),
  'the address must look like yayin.example.com:%s': (a) => t('Enter the address with its port, for example yayin.example.com:{0}.', a[0]!),
  'invalid timestamp service address': () => t('Enter the address of the timestamp service with http:// or https://.'),
  'choose a time within one month from now': () => t('Choose a time that is not in the past and at most one month away.'),
  'a reason and an end within one year are required': () => t('Enter a reason and an end within one year.'),
  'invalid address: %v': () => t('Enter a valid IP address or range.'),
  'enter an IP address or range': () => t('Enter a valid IP address or range.'),
  'the period is empty or too long': () => t('The period is empty or too long.'),
  'choose a time range': () => t('The end must be after the beginning.'),
  // Files
  'empty file': () => t('This file is empty.'),
  'the file contains no audio that can be decoded': () => t('the file contains no audio that can be read'),
  'the file is shorter than one second': () => t('the file is shorter than one second'),
  'conversion took too long': () => t('the conversion took too long'),
  // Backups
  'choose a passphrase for the backups first': () => t('Choose a passphrase for the backups first.'),
  'the address of the storage must look like https://s3.example.com': () => t('Enter the address of the storage like this: https://s3.example.com, without the bucket.'),
  'invalid name of the bucket, region or folder': () => t('The bucket, the region or the folder contains characters that are not possible.'),
  'the number of backups to keep is out of range': () => t('The number of backups to keep is not possible.'),
  'not enough disk space: %d MB free, %d MB needed': (a) => t('Not enough disk space: {0} MB free, {1} MB needed.', a[0]!, a[1]!),
  'the storage answered %s': (a) => t('The storage refused with this answer: {0}', a[0]!),
  'the disk became too full, the backup was stopped': () => t('The disk became too full, so the backup was stopped.'),
  'the stored passphrase or key cannot be read, enter it again': () => t('The stored passphrase or key cannot be read. Enter it again below.'),
  'PostgreSQL does not answer': () => t('The PostgreSQL database did not answer.'),
  interrupted: () => t('Interrupted, because the service was stopped or updated.'),
  // Public pages
  'the text or the list of links is too long': () => t('The text or the list of links is too long.'),
  '%q is not a web address': (a) => t('{0} is not a web address. It must begin with https:// or http://.', a[0]!),
  'every link needs a short name': () => t('Every link needs a name of at most 60 characters.'),
  // 5651 archive
  'the archive service cannot be reached': () => t('The archive service cannot be reached.'),
  'more than %d records match, choose a shorter time': (a) => t('More than {0} records match. Choose a shorter period.', a[0]!),
  '%d file(s) before this one are missing': (a) => t('{0} files before this one are missing', a[0]!),
  'missing; the file is damaged or its manifest was deleted': () => t('missing: the file is damaged or its manifest was deleted'),
  'older files were deleted before the end of the legal period': () => t('older files were deleted before the end of the legal period'),
  'the manifest belongs to %s': (a) => t('the manifest belongs to {0}', a[0]!),
  'the manifest of the file before this one was changed': () => t('the manifest of the file before this one was changed'),
  'the records do not match the manifest': () => t('the records do not match the manifest'),
  'the timestamp belongs to different data': () => t('the timestamp belongs to different data'),
  'block %d is damaged': (a) => t('block {0} is damaged', a[0]!),
  'block %d was changed or the key is wrong': (a) => t('block {0} was changed, or the key is wrong', a[0]!),
  'file ends within a block': () => t('the end of the file is missing'),
  'manifest: %v': (a) => t('manifest: {0}', explain(a[0]!)),
  'records: %v': (a) => t('records: {0}', explain(a[0]!)),
  'timestamp: %v': (a) => t('timestamp: {0}', explain(a[0]!)),
}

const patterns = Object.entries(known).map(([format, text]) => {
  const source = format.replace(/[.*+?^${}()|[\]\\]/g, '\\$&').replace(/%q/g, '"(.*?)"').replace(/%[sdv]/g, '(.*?)')
  return { re: new RegExp(`^${source}$`, 's'), text }
})

/** explain translates a message of the server. Unknown ones, such as those of other programs, stay as they are. */
export function explain(message: string): string {
  const plain = message.replace(/^(archive|damaged): /, '')
  for (const s of [plain, plain.split('\n')[0]!]) {
    for (const { re, text } of patterns) {
      const m = re.exec(s)
      if (m) return text(m.slice(1))
    }
  }
  return plain
}
