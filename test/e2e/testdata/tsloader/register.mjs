// Registers hooks.mjs for the node process the end-to-end tests start with
// --import, so a test script can import the TypeScript SDK source.
import { register } from "node:module";

register("./hooks.mjs", import.meta.url);
