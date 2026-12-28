/* ###
 * Export the recovered function call graph as JSON.
 * Adapted from the Apache-2.0 Ghidra headless skill in mitsuhiko/agent-stuff.
 * @category Export
 */
import ghidra.app.script.GhidraScript;
import ghidra.program.model.listing.Function;
import ghidra.program.model.listing.FunctionIterator;

import java.io.File;
import java.io.FileWriter;
import java.io.PrintWriter;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.TreeSet;

public class ExportCalls extends GhidraScript {
	@Override
	public void run() throws Exception {
		String outputDir = System.getenv("GHIDRA_OUTPUT_DIR");
		if (outputDir == null || outputDir.isEmpty()) {
			outputDir = ".";
		}
		String programName = currentProgram.getName().replaceAll("[^a-zA-Z0-9._-]", "_");
		File outputFile = new File(outputDir, programName + "_calls.json");
		println("Exporting call graph to: " + outputFile.getAbsolutePath());

		Map<String, Set<String>> callGraph = new LinkedHashMap<>();
		Map<String, String> functionAddresses = new LinkedHashMap<>();
		FunctionIterator functions = currentProgram.getFunctionManager().getFunctions(true);
		while (functions.hasNext() && !monitor.isCancelled()) {
			Function func = functions.next();
			String funcName = func.getName();
			functionAddresses.put(funcName, func.getEntryPoint().toString());
			Set<String> calls = new TreeSet<>();
			for (Function called : func.getCalledFunctions(monitor)) {
				calls.add(called.getName());
			}
			callGraph.put(funcName, calls);
		}

		try (PrintWriter writer = new PrintWriter(new FileWriter(outputFile))) {
			writer.println("{");
			writer.println("  \"program\": \"" + escapeJson(currentProgram.getName()) + "\",");
			writer.println("  \"totalFunctions\": " + callGraph.size() + ",");
			writer.println("  \"callGraph\": {");
			boolean firstFunc = true;
			for (Map.Entry<String, Set<String>> entry : callGraph.entrySet()) {
				if (!firstFunc) {
					writer.println(",");
				}
				firstFunc = false;
				writer.print("    \"" + escapeJson(entry.getKey()) + "\": {");
				writer.print("\"address\": \"" + functionAddresses.get(entry.getKey()) + "\", ");
				writer.print("\"calls\": [");
				boolean firstCall = true;
				for (String call : entry.getValue()) {
					if (!firstCall) {
						writer.print(", ");
					}
					firstCall = false;
					writer.print("\"" + escapeJson(call) + "\"");
				}
				writer.print("]}");
			}
			writer.println();
			writer.println("  },");
			writer.println("  \"entryPoints\": [");
			Set<String> called = new TreeSet<>();
			for (Set<String> calls : callGraph.values()) {
				called.addAll(calls);
			}
			boolean first = true;
			for (String func : callGraph.keySet()) {
				if (!called.contains(func)) {
					if (!first) {
						writer.print(", ");
					}
					first = false;
					writer.print("\"" + escapeJson(func) + "\"");
				}
			}
			writer.println("],");
			Map<String, Integer> callerCount = new HashMap<>();
			for (Set<String> calls : callGraph.values()) {
				for (String call : calls) {
					callerCount.merge(call, 1, Integer::sum);
				}
			}
			List<Map.Entry<String, Integer>> sorted = new ArrayList<>(callerCount.entrySet());
			sorted.sort((a, b) -> b.getValue().compareTo(a.getValue()));
			writer.print("  \"mostCalled\": [");
			first = true;
			for (int i = 0; i < Math.min(20, sorted.size()); i++) {
				if (!first) {
					writer.print(", ");
				}
				first = false;
				Map.Entry<String, Integer> e = sorted.get(i);
				writer.print("{\"name\": \"" + escapeJson(e.getKey()) + "\", \"count\": " + e.getValue() + "}");
			}
			writer.println("]");
			writer.println("}");
			println("Exported call graph with " + callGraph.size() + " functions");
		}
	}

	private String escapeJson(String s) {
		if (s == null) {
			return "";
		}
		return s.replace("\\", "\\\\").replace("\"", "\\\"").replace("\n", "\\n").replace("\r", "\\r").replace("\t", "\\t");
	}
}
