// This file is compiled directly with pgbase-legacy.d.ts. It exercises
// runtime globals that cannot be imported from the CommonJS pgbase module.
export {}
import pg = require("pgbase")

const renderedTemplate: string = pg.template.render({ name: "welcome", data: { name: "Ada" } }).output
const objectPage = pg.objects.list({ prefix: "reports/" })
const objectKey: string | undefined = objectPage.Objects[0]?.Key
const objectSize: pg.ExactNumber | undefined = objectPage.Objects[0]?.Size
const objectCursor: string = objectPage.NextCursor
const fileMode: pg.ExactNumber | undefined = pg.filesystem.list({ path: "." })[0]?.type
void renderedTemplate
void objectKey
void objectSize
void objectCursor
void fileMode

$app.runInTransaction((tx) => {
  const database = tx.db()
  database.exec("select 1")
  tx.runInTransaction((nested) => {
    const sameSurface: typeof tx = nested
    void sameSurface
  })
})

const bytes: Uint8Array = $os.readFile("fixture.bin")
const assets = $os.dirFS($filepath.join($os.getwd(), "assets"))
const entries: DirEntry[] = assets.readDir()
const fileBytes: Uint8Array = assets.readFile("fixture.bin")
const entryMode: pg.ExactNumber | undefined = entries[0]?.info().mode()
const paths: string[] = [...assets.walk(), ...assets.walkDir("icons"), ...$filepath.glob("assets/*.txt"), ...$filepath.walkDir("assets")]
const parts: [string, string] = $filepath.split($filepath.fromSlash("assets/fixture.bin"))
const root = $os.openRoot("assets")
root.fs().writeFile("output.bin", fileBytes)
root.close()
const rootedBytes: Uint8Array = $os.openInRoot("assets", "fixture.bin")
// @ts-expect-error Directory reads return bytes, not a Base64 string.
assets.readFile("fixture.bin").toUpperCase()
// @ts-expect-error dirFS only exposes read and traversal operations.
assets.writeFile("output.bin", bytes)
void [entryMode, paths, parts, rootedBytes]
const commandBytes: Uint8Array = $os.cmd("echo", "ok").output()
const httpBody: pg.ExactNumber[] = $http.send({ url: "https://example.test" }).body
const publicError: ApiError = new NotFoundError("missing", { id: "one" })
$mails.sendRecordOTP($app, new Record("users"), "otp", "password")
onRecordCreateRequest((event) => {
  event.next()
  const collection: string = event.data.collection
  const requestID: string = event.data.requestID
  const input = event.data.input
  void collection
  void requestID
  void input
}, "users")
onRecordAfterCreateError((event) => {
  event.next()
  const operation: "create" | "update" | "delete" = event.data.operation
  const recordID: string = event.data.recordID
  void operation
  void recordID
})
onMailerSend((event) => {
  event.next()
  const subject: string = event.data.subject
  void subject
})
onBootstrap((event) => {
  event.next()
  const mode: "embedded" | "server" = event.data.mode
  void mode
})
onBackupCreate((event) => event.next())
onRecordModelCreate((event) => event.next())
onModelCreateSuccess((event) => event.next())

void bytes
void commandBytes
void httpBody
void publicError

const commandResult: OSCommandResult = $os.cmd("echo", "ok").run()
const commandOutput: string = commandResult.output
const commandSucceeded: boolean = commandResult.success
const combinedBytes: Uint8Array = $os.cmd("echo", "ok").combinedOutput()
const statDate: Date = $os.stat("fixture").modTime()
const statSize: pg.ExactNumber = $os.stat("fixture").size()
const httpStatus: pg.ExactNumber = $http.send({url:"https://example.test"}).statusCode
const missingRecordValue: pg.JSONValue | undefined = new Record("notes").get("missing")
const missingFormValue: pg.JSONValue | undefined = new FormData().get("missing")
const appStorage: ConfiguredFilesystemSystem = $app.filesystem().configured()
const aliasStorage: ConfiguredFilesystemSystem = $app.newFilesystem().configured()
const regularFile: boolean = $os.readDir(".")[0].isFile()
const statementItems: Array<Record<string,pg.JSONValue>> = $app.db().query("select 1").items
// @ts-expect-error Command results expose boolean properties, not callable methods.
commandResult.success()
// @ts-expect-error Command builders expose run/output/combinedOutput, not success.
$os.cmd("echo").success()
// @ts-expect-error File metadata timestamps are Date objects.
$os.stat("fixture").modTime().toUpperCase()
void [commandOutput, commandSucceeded, combinedBytes, statDate, statSize, httpStatus, missingRecordValue, missingFormValue, appStorage, aliasStorage, regularFile, statementItems]
