package dev.gosplash.vm.reference

import dev.gosplash.vm.SplashVM
import java.nio.file.Files
import java.nio.file.Path
import kotlin.system.exitProcess

fun main(args: Array<String>) {
    try {
        execute(args)
    } catch (failure: Exception) {
        System.err.println(failure.message ?: failure.javaClass.simpleName)
        exitProcess(1)
    }
}

private fun execute(args: Array<String>) {
    require(args.size >= 2 && !args.last().startsWith("--")) { "expected a dylib and one closed VM artifact" }
    val vm = SplashVM.open(Path.of(args.first()))
    var limits = vm.defaultLimits()
    var canceled = false
    val options = args.asList().subList(1, args.lastIndex).iterator()
    while (options.hasNext()) {
        val option = options.next()
        if (option == "--pre-canceled") {
            canceled = true
            continue
        }
        require(options.hasNext()) { "expected unsigned limit for $option" }
        val limit = requireNotNull(options.next().toULongOrNull()) { "expected unsigned limit for $option" }
        limits = when (option) {
            "--max-instructions" -> limits.copy(instructions = limit)
            "--max-aggregate-slots" -> limits.copy(aggregateSlots = limit)
            "--max-output-bytes" -> limits.copy(outputBytes = limit)
            else -> throw IllegalArgumentException("unknown option $option")
        }
    }

    val bytes = Files.newInputStream(Path.of(args.last())).use {
        it.readNBytes(SplashVM.MAX_CLOSED_ARTIFACT_BYTES + 1)
    }
    vm.load(bytes).use { it.instantiate(limits) }.use { instance ->
        vm.invocation().use { invocation ->
            if (canceled) invocation.cancel()
            val result = instance.run(invocation)
            System.out.write(result.output)
            System.out.flush()
            result.failure?.let { throw it }
        }
    }
}
