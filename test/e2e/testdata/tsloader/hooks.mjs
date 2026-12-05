// Resolve hooks that let node run the TypeScript SDK straight from
// sdks/podium-ts/src. The SDK imports its own modules with the ".js"
// specifiers that a compiled build resolves, so a relative ".js" specifier
// that names no file is retried with ".ts". node's type transform
// (--experimental-transform-types) compiles each file as it loads.
export async function resolve(specifier, context, next) {
  try {
    return await next(specifier, context);
  } catch (err) {
    const relative = specifier.startsWith(".") || specifier.startsWith("/") || specifier.startsWith("file:");
    if (err?.code === "ERR_MODULE_NOT_FOUND" && relative && specifier.endsWith(".js")) {
      return next(specifier.slice(0, -3) + ".ts", context);
    }
    throw err;
  }
}
