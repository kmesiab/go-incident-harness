/* ###
 * Export a summary plus decompilation, functions, strings, symbols and calls.
 * Adapted from the Apache-2.0 Ghidra headless skill in mitsuhiko/agent-stuff.
 * @category Export
 */
import ghidra.app.script.GhidraScript;
import ghidra.program.model.listing.Function;
import ghidra.program.model.listing.FunctionIterator;
import ghidra.program.model.mem.MemoryBlock;

import java.io.File;
import java.io.FileWriter;
import java.io.PrintWriter;

public class ExportAll extends GhidraScript {
	@Override
	public void run() throws Exception {
		String outputDir = System.getenv("GHIDRA_OUTPUT_DIR");
		if (outputDir == null || outputDir.isEmpty()) {
			outputDir = ".";
		}
		String programName = currentProgram.getName().replaceAll("[^a-zA-Z0-9._-]", "_");
		println("Exporting analysis for " + currentProgram.getName() + " to " + outputDir);
		exportSummary(outputDir, programName);
		runScript("ExportDecompiled.java");
		runScript("ExportFunctions.java");
		runScript("ExportStrings.java");
		runScript("ExportSymbols.java");
		runScript("ExportCalls.java");
		println("Export complete");
	}

	private void exportSummary(String outputDir, String programName) throws Exception {
		File outputFile = new File(outputDir, programName + "_summary.txt");
		try (PrintWriter writer = new PrintWriter(new FileWriter(outputFile))) {
			writer.println("Binary analysis summary");
			writer.println("File: " + currentProgram.getName());
			writer.println("Architecture: " + currentProgram.getLanguage().getProcessor());
			writer.println("Address size: " + currentProgram.getLanguage().getLanguageDescription().getSize() + " bit");
			writer.println("Big endian: " + currentProgram.getLanguage().isBigEndian());
			writer.println("Compiler: " + currentProgram.getCompilerSpec().getCompilerSpecID());
			int total = 0, external = 0, thunks = 0;
			FunctionIterator funcs = currentProgram.getFunctionManager().getFunctions(true);
			while (funcs.hasNext()) {
				Function f = funcs.next();
				total++;
				if (f.isExternal()) {
					external++;
				}
				if (f.isThunk()) {
					thunks++;
				}
			}
			writer.println("Functions: " + total + " total, " + external + " external, " + thunks + " thunks");
			writer.println("Memory:");
			for (MemoryBlock block : currentProgram.getMemory().getBlocks()) {
				writer.println("  " + block.getName() + ": " + block.getStart() + " - " + block.getEnd() +
					" (" + block.getSize() + " bytes)" +
					(block.isRead() ? " R" : "") +
					(block.isWrite() ? " W" : "") +
					(block.isExecute() ? " X" : ""));
			}
		}
	}
}
