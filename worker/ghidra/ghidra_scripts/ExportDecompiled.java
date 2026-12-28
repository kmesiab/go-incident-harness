/* ###
 * Export decompiled C for recovered functions.
 * Adapted from the Apache-2.0 Ghidra headless skill in mitsuhiko/agent-stuff.
 * @category Export
 */
import ghidra.app.decompiler.DecompInterface;
import ghidra.app.decompiler.DecompileOptions;
import ghidra.app.decompiler.DecompileResults;
import ghidra.app.script.GhidraScript;
import ghidra.program.model.listing.Function;
import ghidra.program.model.listing.FunctionIterator;

import java.io.File;
import java.io.FileWriter;
import java.io.PrintWriter;

public class ExportDecompiled extends GhidraScript {
	@Override
	public void run() throws Exception {
		String outputDir = System.getenv("GHIDRA_OUTPUT_DIR");
		if (outputDir == null || outputDir.isEmpty()) {
			outputDir = ".";
		}
		String programName = currentProgram.getName().replaceAll("[^a-zA-Z0-9._-]", "_");
		File outputFile = new File(outputDir, programName + "_decompiled.c");
		println("Decompiling functions to: " + outputFile.getAbsolutePath());

		DecompInterface decompiler = new DecompInterface();
		decompiler.setOptions(new DecompileOptions());
		if (!decompiler.openProgram(currentProgram)) {
			printerr("Failed to initialize decompiler: " + decompiler.getLastMessage());
			return;
		}
		try (PrintWriter writer = new PrintWriter(new FileWriter(outputFile))) {
			writer.println("/* Decompiled from: " + currentProgram.getName() + " */");
			writer.println("/* Architecture: " + currentProgram.getLanguage().getProcessor() + " */");
			writer.println();
			FunctionIterator functions = currentProgram.getFunctionManager().getFunctions(true);
			int count = 0;
			int failed = 0;
			while (functions.hasNext() && !monitor.isCancelled()) {
				Function func = functions.next();
				if (func.isExternal() || func.isThunk()) {
					continue;
				}
				DecompileResults results = decompiler.decompileFunction(func, 30, monitor);
				if (results.decompileCompleted()) {
					writer.println("/* Function: " + func.getName() + " @ " + func.getEntryPoint() + " */");
					writer.println(results.getDecompiledFunction().getC());
					writer.println();
					count++;
				} else {
					writer.println("/* FAILED TO DECOMPILE: " + func.getName() + " @ " + func.getEntryPoint() + " */");
					writer.println();
					failed++;
				}
			}
			println("Decompiled " + count + " functions (" + failed + " failed)");
		} finally {
			decompiler.dispose();
		}
	}
}
