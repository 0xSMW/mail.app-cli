const fs = require('node:fs');
const vm = require('node:vm');

const args = process.argv.slice(2);
if (args.length !== 4 || args[0] !== '-l' || args[1] !== 'JavaScript' || args[2] !== '-e') {
 throw new Error('expected a JavaScript automation script');
}
const mode = process.env.LEGACY_DRAFT_FIXTURE_MODE;
const mutationLog = process.env.LEGACY_DRAFT_FIXTURE_MUTATIONS;

function account(name, id) {
 const folders = [];
 const mailboxes = () => folders;
 mailboxes.byName = name => {
  const box = folders.find(folder => folder.name() === name);
  if (!box) throw new Error('Missing named mailbox');
  return box;
 };
 return {name: () => name, id: () => id, mailboxes,
  emailAddresses: () => [id + '@example.test'], userName: () => id,
  accountType: () => 'IMAP', enabled: () => true};
}

function mailbox(owner, name, fixturePath, drafts) {
 const box = {name: () => name, account: () => owner, container: () => owner, mailboxes: () => []};
 const messages = drafts.map(({id, date, deleted}) => {
  let statusReads = 0;
  return {
   id: () => id,
   mailbox: () => box,
   deletedStatus: () => {
    statusReads++;
    if (mode === 'malformed-deleted') return null;
    return Boolean(deleted) || (mode === 'stale' && id === 42 && statusReads > 1);
   },
   dateReceived: () => new Date(date), dateSent: () => new Date(date),
   subject: () => fixturePath + ' ' + id, sender: () => 'editor@example.test',
   readStatus: () => true, flaggedStatus: () => false, messageSize: () => 123,
   messageId: () => `<draft-${id}@example.test>`,
   allHeaders: () => `From: editor@example.test\nTo: reader@example.test\nMessage-ID: <draft-${id}@example.test>`,
   source: () => { throw new Error('Raw source unavailable'); },
   content: () => {
    if (mode === 'body-unavailable') throw new Error('Body unavailable');
    if (mode === 'body-timeout' || (mode === 'second-body-chunk-timeout' && id === 100) ||
        (mode === 'uncached-body-timeout' && id === 41)) {
     Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 10000);
    }
    if (mode === 'body-transport') throw Object.assign(new Error('Body transport unavailable'), {errorNumber: -609});
    return 'Draft body https://example.test/';
   },
   toRecipients: () => [{address: () => 'reader@example.test'}],
   ccRecipients: () => [], bccRecipients: () => [],
   delete: () => {
    if (!mutationLog) throw new Error('Mutation log is required to delete a fixture draft');
    fs.appendFileSync(mutationLog, `${fixturePath}:${id}\n`);
   }
  };
 });
 box.messages = () => messages;
 box.messages.id = () => messages.map(message => message.id());
 box.messages.dateReceived = () => messages.map(message => message.dateReceived());
 box.messages.deletedStatus = () => messages.map(message => message.deletedStatus());
 box.messages.byId = id => {
  const message = messages.find(message => message.id() === id);
  if (!message) throw new Error('Missing exact ID');
  return message;
 };
 box.messages.whose = filter => () => messages.filter(message => message.id() === filter.id._equals);
 return box;
}

const workspace = account('Workspace', 'workspace-id');
const personal = account('Personal', 'personal-id');
const unused = account('Unused', 'unused-id');
const accounts = [workspace, personal, unused];
if (mode === 'duplicate-account') accounts.push(account('Workspace', 'duplicate-name'));
if (mode === 'duplicate-owner') accounts.push(account('Alias', 'workspace-id'));

const old = {id: 41, date: '2026-12-01T00:00:00Z'};
const latest = {id: 42, date: '2026-12-03T00:00:00Z'};
const middle = {id: 50, date: '2026-12-02T00:00:00Z'};
const tombstone = {id: 43, date: '2026-12-04T00:00:00Z', deleted: true};
const roleDrafts = [old, latest, tombstone];
if (mode === 'duplicate-mailbox-id') roleDrafts.push(latest);
if (mode === 'second-body-chunk-timeout') {
 for (let id = 100; id <= 110; id++) roleDrafts.push({id, date: Date.UTC(2026, 11, id - 95)});
}
const workspaceDrafts = mailbox(workspace, 'Bozze', '[Gmail]/Bozze', roleDrafts);
const personalDrafts = mailbox(personal, 'Drafts', 'Personal/Drafts', mode === 'ambiguous-id' ? [middle, latest] : [middle]);
const ordinaryDrafts = mailbox(workspace, 'Drafts', 'Workspace/Drafts', []);
const leafDecoy = mailbox(workspace, 'Bozze', 'Workspace/Bozze', [latest]);
workspace.mailboxes().push(ordinaryDrafts);
if (mode !== 'baseline-explicit') workspace.mailboxes().push(leafDecoy);
const gmail = {name: () => '[Gmail]', container: () => workspace, mailboxes: () => [workspaceDrafts]};
workspaceDrafts.container = () => gmail;
workspace.mailboxes().push(gmail);
personal.mailboxes().push(personalDrafts);

const roles = [workspaceDrafts, personalDrafts];
if (mode === 'duplicate-role') roles.push(ordinaryDrafts);
let roleReads = 0;
let workspaceQueries = 0;
if (mode === 'moved-message' || mode === 'outside-mailbox' || mode === 'body-moved-message') {
 const scopedQuery = workspaceDrafts.messages.whose;
 workspaceDrafts.messages.whose = filter => () => {
  workspaceQueries++;
  if (mode === 'outside-mailbox' || (mode === 'moved-message' && workspaceQueries > 1) ||
      (mode === 'body-moved-message' && args[3].includes('const requests = '))) {
   return leafDecoy.messages.whose(filter)();
  }
  return scopedQuery(filter)();
 };
 workspaceDrafts.messages.byId = id => leafDecoy.messages.byId(id);
}
const mail = {accounts: () => accounts, draftsMailbox: () => ({mailboxes: () => {
 roleReads++;
 if ((mode === 'role-swapped' && roleReads > 1) || (mode === 'body-role-swapped' && args[3].includes('const requests = '))) {
  return [leafDecoy, personalDrafts];
 }
 return roles;
}})};
mail.accounts.byName = name => {
 const account = accounts.find(account => account.name() === name);
 if (!account) throw new Error('Missing named account');
 return account;
};
process.stdout.write(vm.runInNewContext(args[3], {
 Application: name => {
  if (name !== 'Mail') throw new Error('Unexpected application');
  return mail;
 },
 ObjC: {import: () => {}}, reply: () => {},
}));
