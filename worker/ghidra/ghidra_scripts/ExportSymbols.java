/* ###
 * Export imports, exports and other symbols as JSON.
 * Adapted from the Apache-2.0 Ghidra headless skill in mitsuhiko/agent-stuff.
 * @category Export
 */
import ghidra.app.script.GhidraScript;
import ghidra.program.model.listing.Function;
import ghidra.program.model.listing.FunctionIterator;
import ghidra.program.model.symbol.SourceType;
import ghidra.program.model.symbol.Symbol;
import ghidra.program.model.symbol.SymbolIterator;
import ghidra.program.model.symbol.SymbolTable;

import java.io.File;
import java.io.FileWriter;
import java.io.PrintWriter;

public class ExportSymbols extends GhidraScript {
	@Override
	public void run() throws Exception {
		String outputDir = System.getenv("GHIDRA_OUTPUT_DIR");
		if (outputDir == null || outputDir.isEmpty()) {
			outputDir = ".";
		}
		String programName = currentProgram.getName().replaceAll("[^a-zA-Z0-9._-]", "_");
		File outputFile = new File(outputDir, programName + "_symbols.json");
		println("Exporting symbols to: " + outputFile.getAbsolutePath());

		SymbolTable symbolTable = currentProgram.getSymbolTable();
		try (PrintWriter writer = new PrintWriter(new FileWriter(outputFile))) {
			writer.println("{");
			writer.println("  \"program\": \"" + escapeJson(currentProgram.getName()) + "\",");
			writer.println("  \"imports\": [");
			boolean first = true;
			int importCount = 0;
			SymbolIterator externalSymbols = symbolTable.getExternalSymbols();
			while (externalSymbols.hasNext() && !monitor.isCancelled()) {
				Symbol sym = externalSymbols.next();
				if (!first) {
					writer.println(",");
				}
				first = false;
				writer.println("    {");
				writer.println("      \"name\": \"" + escapeJson(sym.getName()) + "\",");
				writer.println("      \"address\": \"" + sym.getAddress() + "\",");
				writer.println("      \"namespace\": \"" + escapeJson(sym.getParentNamespace().getName()) + "\",");
				writer.println("      \"type\": \"" + sym.getSymbolType() + "\"");
				writer.print("    }");
				importCount++;
			}
			writer.println();
			writer.println("  ],");
			writer.println("  \"exports\": [");
			first = true;
			int exportCount = 0;
			FunctionIterator allFunctions = currentProgram.getFunctionManager().getFunctions(true);
			while (allFunctions.hasNext() && !monitor.isCancelled()) {
				Function func = allFunctions.next();
				Symbol sym = func.getSymbol();
				if (sym.isExternalEntryPoint() || sym.getSource() == SourceType.IMPORTED) {
					if (!first) {
						writer.println(",");
					}
					first = false;
					writer.println("    {");
					writer.println("      \"name\": \"" + escapeJson(func.getName()) + "\",");
					writer.println("      \"address\": \"" + func.getEntryPoint() + "\",");
					writer.println("      \"signature\": \"" + escapeJson(func.getPrototypeString(false, false)) + "\"");
					writer.print("    }");
					exportCount++;
				}
			}
			writer.println();
			writer.println("  ],");
			writer.println("  \"symbols\": [");
			first = true;
			int symbolCount = 0;
			SymbolIterator allSymbols = symbolTable.getAllSymbols(true);
			while (allSymbols.hasNext() && !monitor.isCancelled()) {
				Symbol sym = allSymbols.next();
				if (sym.getSource() == SourceType.DEFAULT) {
					continue;
				}
				if (!first) {
					writer.println(",");
				}
				first = false;
				writer.println("    {");
				writer.println("      \"name\": \"" + escapeJson(sym.getName()) + "\",");
				writer.println("      \"address\": \"" + sym.getAddress() + "\",");
				writer.println("      \"type\": \"" + sym.getSymbolType() + "\",");
				writer.println("      \"source\": \"" + sym.getSource() + "\",");
				writer.println("      \"namespace\": \"" + escapeJson(sym.getParentNamespace().getName()) + "\",");
				writer.println("      \"primary\": " + sym.isPrimary());
				writer.print("    }");
				symbolCount++;
				if (symbolCount >= 10000) {
					writer.println(",");
					writer.println("    {\"_truncated\": true, \"_message\": \"Output truncated at 10000 symbols\"}");
					break;
				}
			}
			writer.println();
			writer.println("  ],");
			writer.println("  \"summary\": {");
			writer.println("    \"imports\": " + importCount + ",");
			writer.println("    \"exports\": " + exportCount + ",");
			writer.println("    \"symbols\": " + symbolCount);
			writer.println("  }");
			writer.println("}");
			println("Exported " + importCount + " imports, " + exportCount + " exports, " + symbolCount + " symbols");
		}
	}

	private String escapeJson(String s) {
		if (s == null) {
			return "";
		}
		return s.replace("\\", "\\\\").replace("\"", "\\\"").replace("\n", "\\n").replace("\r", "\\r").replace("\t", "\\t");
	}
}
